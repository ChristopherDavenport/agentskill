package agentskill

import (
	"cmp"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"unicode"
)

// Catalog is the skills found by [Discover]: the winners in source
// order, the duplicates they shadowed, and every problem found on the
// way.
type Catalog struct {
	// Skills holds the skills the prompt lists, in source order and
	// then directory-name order. A skill with problems is still here;
	// a product that wants only valid skills filters on Problems.
	Skills []*Skill
	// Shadowed holds skills whose name an earlier source had already
	// claimed, kept so a product can report them. Each one's
	// [Skill.ShadowedBy] names the skill that holds the name.
	Shadowed []*Skill
	// Problems maps a skill's location to what [Skill.Validate]
	// reported, or to the one error that stopped it loading. A
	// directory skipped for a skill file misnamed in case alone has its
	// [Warning] under that file's location.
	Problems map[string][]Problem
}

// Discover loads every skill under the sources: each direct child
// directory holding a SKILL.md is one skill. Sources are searched in
// order and the first skill with a given name wins, as PATH resolves a
// command, so a caller lists the most specific source first. A later
// skill of a taken name is shadowed, unless its source has a
// [Source.Qualifier], in which case it is listed under the qualified
// name, and shadowed only if that is taken too. A child without a
// SKILL.md is not a skill and is skipped; one holding a file named
// SKILL.md in another case, such as Skill.md, is skipped on every host
// with a [Warning] in Problems under that file's location.
//
// A skill [Catalog.Listed] will not offer, for want of a name or a
// description or for a colon in its name, is kept in Skills but claims no name, so it never
// shadows a skill that could be offered.
//
// A skill that fails to load is not fatal: the error goes into Problems
// under its location and discovery continues. The skills of a source with
// [Source.Skills] are taken from there, nothing read. A source whose FS cannot
// be read at its root is an error, because a missing local directory
// should be skipped by the caller on [Dir]'s error, not silently here.
// So is a qualifier holding whitespace or a control character, and a source
// of Skills without one, and so
// are two sources with one Location, a trailing slash aside, whose skills of one directory
// name would share a location in the prompt and a key in Problems.
func Discover(sources ...Source) (*Catalog, error) {
	c := &Catalog{Problems: map[string][]Problem{}}
	// seen maps each claimed name to the skill that claimed it and the
	// index of its source, so a qualifier applies only to a name taken
	// by an earlier source, a source's own duplicate is shadowed, and a
	// shadowed skill can name the one that holds its name.
	type claim struct {
		source int
		skill  *Skill
	}
	seen := map[string]claim{}
	locations := map[string]int{}
	for i, src := range sources {
		// joinLocation drops a trailing slash, so "b" and "b/" name
		// the same skills.
		loc := strings.TrimSuffix(src.Location, "/")
		if prior, ok := locations[loc]; ok {
			return nil, fmt.Errorf("agentskill: sources %d and %d share the location %q; give each source its own", prior, i, src.Location)
		}
		locations[loc] = i
		if strings.IndexFunc(src.Qualifier, badQualifierRune) >= 0 {
			return nil, fmt.Errorf("agentskill: source %q has qualifier %q; a qualifier may not hold whitespace or control characters", src.Location, src.Qualifier)
		}
		add := func(s *Skill, qualifier string) {
			if problems := s.Validate(); len(problems) > 0 {
				c.Problems[s.Location] = problems
			}
			if !listable(s) {
				c.Skills = append(c.Skills, s)
				return
			}
			if prior, ok := seen[s.Name]; ok && prior.source < i {
				qualifier = cmp.Or(qualifier, src.Qualifier)
			}
			s.Qualifier = qualifier
			key := s.ListedName()
			if winner, ok := seen[key]; ok {
				s.Qualifier = ""
				s.ShadowedBy = winner.skill.Location
				c.Shadowed = append(c.Shadowed, s)
				return
			}
			seen[key] = claim{source: i, skill: s}
			c.Skills = append(c.Skills, s)
		}
		if src.Skills != nil {
			if src.Qualifier == "" {
				return nil, fmt.Errorf("agentskill: source %q has Skills and no Qualifier, without which two of one name could not be told apart", src.Location)
			}
			named := map[string]int{}
			for _, s := range src.Skills {
				named[s.Name]++
			}
			for _, s := range src.Skills {
				own, qualifier := *s, ""
				own.ShadowedBy = ""
				if named[s.Name] > 1 {
					qualifier = joinLocation(src.Qualifier, s.within)
				}
				add(&own, strings.TrimSuffix(qualifier, "/"))
			}
			continue
		}
		if src.FS == nil {
			return nil, fmt.Errorf("agentskill: source %q has no FS", src.Location)
		}
		entries, err := fs.ReadDir(src.FS, ".")
		if err != nil {
			return nil, fmt.Errorf("agentskill: read source %q: %w", src.Location, err)
		}
		for _, e := range entries {
			if !isDir(src.FS, e) {
				continue
			}
			location := joinLocation(src.Location, e.Name())
			file, misnamed, ok := findSkillFile(src.FS, e.Name())
			if !ok {
				if misnamed != "" {
					c.Problems[joinLocation(location, misnamed)] = []Problem{{Severity: Warning, Message: fmt.Sprintf(
						"Skill file must be named SKILL.md, not %s; the directory is not a skill", misnamed)}}
				}
				continue
			}
			sub, err := fs.Sub(src.FS, e.Name())
			if err != nil {
				c.Problems[joinLocation(location, file)] = []Problem{{Severity: Error, Message: err.Error()}}
				continue
			}
			s, err := Load(skillDirFS{sub, src.FS, e.Name()}, location)
			if err != nil {
				c.Problems[joinLocation(location, file)] = []Problem{{Severity: Error, Message: err.Error()}}
				continue
			}
			add(s, "")
		}
	}
	return c, nil
}

// skillDirFS is one directory of a source: what [fs.Sub] gives, with the source's
// Stat. Without one [fs.Stat] opens the file, and to open a pipe is to wait.
type skillDirFS struct {
	fs.FS
	of  fs.FS
	dir string
}

func (s skillDirFS) ReadDir(name string) ([]fs.DirEntry, error) { return fs.ReadDir(s.FS, name) }
func (s skillDirFS) ReadFile(name string) ([]byte, error)       { return fs.ReadFile(s.FS, name) }
func (s skillDirFS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	return fs.Stat(s.of, path.Join(s.dir, name))
}

// badQualifierRune reports a rune a qualifier may not hold: one that
// would break the prompt's one-line name or read as two names.
func badQualifierRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

// listable reports whether the model can be offered the skill: it has
// a name to call it by and a description to choose it from, and the
// name holds no colon, which the specification never allows and which
// would pass for a qualified name.
func listable(s *Skill) bool {
	return s.Name != "" && s.Description != "" && !strings.Contains(s.Name, ":")
}

// DiscoverDirs is [Discover] over [Dir] for each path. A path that is
// not a directory is an error.
func DiscoverDirs(dirs ...string) (*Catalog, error) {
	sources := make([]Source, 0, len(dirs))
	for _, dir := range dirs {
		src, err := Dir(dir)
		if err != nil {
			return nil, err
		}
		sources = append(sources, src)
	}
	return Discover(sources...)
}

// isDir reports whether the entry is a directory, following a symlink
// to one. A link the source refuses, as [Dir] refuses one leading
// outside, is not followed.
func isDir(fsys fs.FS, e fs.DirEntry) bool {
	if e.IsDir() {
		return true
	}
	if e.Type()&fs.ModeSymlink == 0 {
		return false
	}
	info, err := fs.Stat(fsys, e.Name())
	return err == nil && info.IsDir()
}

// findSkillFile returns the name of the skill file in the child
// directory as its listing spells it, preferring the uppercase spelling.
// The listing is compared exactly, as [Load] compares it: a probe for
// SKILL.md finds a Skill.md on a case-insensitive file system and not on
// a case-sensitive one, so the same tree held a skill on macOS and none
// on Linux. When there is no skill file, misnamed is a file that would
// be one but for its case, so Discover can say why the directory is
// skipped.
//
// A child that cannot be listed falls back to probing, as Load does.
func findSkillFile(fsys fs.FS, dir string) (file, misnamed string, ok bool) {
	if entries, err := fs.ReadDir(fsys, dir); err == nil {
		if file, ok := listedSkillFile(entries); ok {
			return file, "", true
		}
		misnamed, _ := misnamedSkillFile(entries)
		return "", misnamed, false
	}
	for _, name := range skillFiles {
		if info, err := fs.Stat(fsys, dir+"/"+name); err == nil && !info.IsDir() {
			return name, "", true
		}
	}
	return "", "", false
}

// Listed returns the skills the model is offered, in catalog order:
// the winners that have both a name to call them by and a description
// to choose them from. A skill missing either cannot be used, since
// the name is the only handle the tool takes and the description is
// the only thing the model chooses on, so it is left out of
// [Catalog.Prompt], [Catalog.Names], [Catalog.Lookup] and the tool,
// as the client implementation guide says to skip it and as the
// reference's to_prompt refuses to render it.
//
// A skill whose name holds a colon is left out too, where the reference
// would render it: the specification never allows one, and listed it
// would claim the "<qualifier>:<name>" a [Source.Qualifier] gives
// another skill, so that the model reached the wrong one.
//
// It stays in Skills and its problems stay in Problems, so a product
// can still list a broken skill and say what is wrong with it, which
// is why they are loaded at all.
func (c *Catalog) Listed() []*Skill {
	listed := make([]*Skill, 0, len(c.Skills))
	for _, s := range c.Skills {
		if !listable(s) {
			continue
		}
		listed = append(listed, s)
	}
	return listed
}

// Lookup returns the skill listed as name, its [Skill.ListedName],
// among the skills [Catalog.Listed] offers, so what the model can be
// served is what the prompt lists.
func (c *Catalog) Lookup(name string) (*Skill, bool) {
	if name == "" {
		return nil, false
	}
	for _, s := range c.Listed() {
		if s.ListedName() == name {
			return s, true
		}
	}
	return nil, false
}

// Names returns the listed names of the skills [Catalog.Listed]
// offers, in catalog order.
func (c *Catalog) Names() []string {
	listed := c.Listed()
	names := make([]string, 0, len(listed))
	for _, s := range listed {
		names = append(names, s.ListedName())
	}
	return names
}

// Prompt renders the available_skills block in the exact shape of the
// reference library's to_prompt: one skill entry per skill in catalog
// order, its listed name, description and location each on their own
// line between their tags, with the name and description HTML-escaped.
// For local sources without a [Source.Qualifier] the output is byte for
// byte what skills-ref to-prompt prints for the same directories; the
// reference has no qualified names. An empty catalog renders the empty
// block.
//
// Only the skills [Catalog.Listed] offers are rendered: an entry the
// model cannot call, because the skill has no name, or choose, because
// it has no description, would cost tokens on every turn and offer a
// pointer that goes nowhere. The reference refuses to render the whole
// block over such a set; this renders the rest.
func (c *Catalog) Prompt() string {
	var b strings.Builder
	b.WriteString("<available_skills>\n")
	for _, s := range c.Listed() {
		b.WriteString("<skill>\n<name>\n")
		b.WriteString(escape(s.ListedName()))
		b.WriteString("\n</name>\n<description>\n")
		b.WriteString(escape(s.Description))
		b.WriteString("\n</description>\n<location>\n")
		b.WriteString(s.Location)
		b.WriteString("\n</location>\n</skill>\n")
	}
	b.WriteString("</available_skills>")
	return b.String()
}

// Usage is one paragraph telling the model how to use the skills the
// prompt lists through the skill tool. A product appends it to
// [Catalog.Prompt] when it offers [Catalog.Tool].
func (c *Catalog) Usage() string {
	return "When a task matches a skill's description, call the `skill` tool with the skill's name to read its instructions and the list of its files, then call it again with a path to read a file. Follow the instructions before doing the task."
}

// escape is Python's html.escape: the five characters, with the
// apostrophe as &#x27;.
var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;").Replace
