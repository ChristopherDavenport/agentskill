package agentskill

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// The most one skill may hold as an [Entry]: the limits of the MCP skills
// extension, which every host has to take and no server should pass.
const (
	MaxEntryFiles = 512
	MaxEntryBytes = 16 << 20
)

// Entry is a skill as a server of the MCP skills extension,
// io.modelcontextprotocol/skills, lists it: the frontmatter, and every file
// with its size and digest. [Skill.Entry] makes one of a skill that is here,
// and [FromEntry] a skill of one that is elsewhere.
type Entry struct {
	// URI is the skill's SKILL.md. Its directory is the skill, and is named
	// as the skill is.
	URI string `json:"uri"`
	// Frontmatter is that of the SKILL.md, every key of it.
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   Resources      `json:"resources"`
}

// Resources are all of a skill's files, its SKILL.md among them. Nil is a
// skill whose server lists none, having them made as they are read: the
// string "dynamic" on the wire, as which anything else but a list is read too.
type Resources []Resource

// Resource is one file of a skill.
type Resource struct {
	URI string `json:"uri"`
	// Digest is "sha256:" and the hex digest of the file's bytes.
	Digest string `json:"digest"`
	// Size is how many bytes there are.
	Size int64 `json:"size"`
}

// MarshalJSON writes the list, or "dynamic" for none.
func (r Resources) MarshalJSON() ([]byte, error) {
	if r == nil {
		return []byte(`"dynamic"`), nil
	}
	return json.Marshal([]Resource(r))
}

// UnmarshalJSON reads a list. What is none, or a broken one, is nil, which
// [FromEntry] refuses: one bad skill does not spoil a listing.
func (r *Resources) UnmarshalJSON(data []byte) error {
	var list []Resource
	if err := json.Unmarshal(data, &list); err != nil {
		list = nil
	}
	*r = list
	return nil
}

// Entry returns the skill as a server lists it at root, the URI of its
// directory, such as "skill://acme/refunds": its files read and digested now.
// It fails for a skill a host of the extension would refuse, one over the
// limits or without a valid name and description say, and for one whose skill
// file is spelled other than SKILL.md. Keys the specification does not know
// are passed on, as the extension asks.
func (s *Skill) Entry(root string) (Entry, error) {
	if s.file != skillFiles[0] {
		return Entry{}, errors.New("a skill is served only from a file named SKILL.md")
	}
	for _, p := range s.Validate() {
		if p.Severity == Error && (p.Field == keyName || p.Field == keyDescription) {
			return Entry{}, errors.New(p.Message)
		}
	}
	files, err := s.list(MaxEntryFiles - 1)
	if err != nil {
		return Entry{}, err
	}
	e, left := Entry{Resources: Resources{}}, int64(MaxEntryBytes)
	for _, name := range append([]string{s.file}, files...) {
		data, err := readFile(s.FS, name, left)
		if err != nil {
			return Entry{}, err
		}
		left -= int64(len(data))
		r := Resource{URI: root + "/" + (&url.URL{Path: name}).EscapedPath(), Digest: digest(data), Size: int64(len(data))}
		if name == s.file {
			e.URI = r.URI
			if e.Frontmatter, err = frontmatter(data); err != nil {
				return Entry{}, err
			}
		}
		e.Resources = append(e.Resources, r)
	}
	if _, err := e.files(); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// FromEntry returns the skill e lists, whose files read fetches by their URI
// from the server that listed it. That URI is the server's text, of any scheme:
// read asks that server for it and never opens it by its scheme. server is the host's own name for that
// server, never the server's; the skill's Location is it and the URI, which
// together say which skill this is. It may not hold whitespace.
//
// Nothing is fetched until the skill is read, and only the files e lists can
// be. Each is held to its size and digest, and the SKILL.md to e's
// frontmatter, whenever it is read; one that differs, or that e does not list,
// is [ErrSkillChanged], and the host lists the skills again. How much a server
// may send for one read is read's to bound: the size is compared once the bytes
// are here. All this says the server is consistent. It does not say the server
// can be trusted: the text is a server's, and [Skill.Rules] of it are none.
//
// An entry that breaks the extension's rules is an error: one over the
// limits, whose directory is not named as the skill, or that does not list
// its files, since what would be read could then not be checked.
//
// The skill has no Body until it is read, and its [Skill.FrontmatterSHA256] is
// of the frontmatter in e, not of the bytes in the file. [Discover] takes it
// in [Source.Skills].
func FromEntry(server string, e Entry, read func(ctx context.Context, uri string) ([]byte, error)) (*Skill, error) {
	if server == "" || strings.ContainsFunc(server, func(r rune) bool { return badQualifierRune(r) || r == '<' || r == '>' }) {
		return nil, fmt.Errorf("agentskill: %q cannot name a server", server)
	}
	files, err := e.files()
	if err != nil {
		return nil, fmt.Errorf("agentskill: skill %q of %s: %w", e.URI, server, err)
	}
	front, err := yaml.Marshal(e.Frontmatter)
	if err != nil {
		return nil, fmt.Errorf("agentskill: skill %q of %s: %w", e.URI, server, err)
	}
	s, err := Parse([]byte("---\n" + string(front) + "---\n"))
	if err != nil {
		return nil, fmt.Errorf("agentskill: skill %q of %s: %w", e.URI, server, err)
	}
	if s.front, err = json.Marshal(e.Frontmatter); err != nil {
		return nil, fmt.Errorf("agentskill: skill %q of %s: %w", e.URI, server, err)
	}
	s.file, s.DirName = skillFiles[0], s.Name
	s.Server, s.Location = server, server+" "+e.URI
	_, dir, _ := strings.Cut(path.Dir(path.Dir(e.URI)), ":/")
	s.within = strings.Trim(dir, "/")
	s.FS = &entryFS{ctx: context.Background(), front: e.Frontmatter, files: files, read: read}
	return s, nil
}

var (
	errTooLarge = fmt.Errorf("it is over the %d bytes a skill may have", MaxEntryBytes)
	errTooMany  = fmt.Errorf("it has more files than the %d a skill may have", MaxEntryFiles)
	digestForm  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// files checks e and returns its files by their path in the skill.
func (e Entry) files() (map[string]Resource, error) {
	root, ok := strings.CutSuffix(e.URI, "/"+skillFiles[0])
	if !ok || strings.ContainsFunc(e.URI, notInURI) {
		return nil, errors.New("its uri is not that of a SKILL.md")
	}
	name, _ := e.Frontmatter[keyName].(string)
	if dir, err := url.PathUnescape(path.Base(root)); err != nil || name == "" || dir != name {
		return nil, fmt.Errorf("its directory is not named %q, as the skill is", name)
	}
	if e.Resources == nil {
		return nil, errors.New("its files are not listed, so what they hold cannot be checked")
	}
	if len(e.Resources) > MaxEntryFiles {
		return nil, errTooMany
	}
	files := make(map[string]Resource, len(e.Resources))
	var total int64
	for _, r := range e.Resources {
		p, ok := pathIn(root, r.URI)
		if !ok {
			return nil, fmt.Errorf("%q is not a file in it", r.URI)
		}
		if _, ok := files[p]; ok {
			return nil, fmt.Errorf("%q is listed twice", r.URI)
		}
		if !digestForm.MatchString(r.Digest) || r.Size < 0 {
			return nil, fmt.Errorf("%q has no digest or no size", r.URI)
		}
		if r.Size > MaxEntryBytes-total {
			return nil, errTooLarge
		}
		total += r.Size
		files[p] = r
	}
	if files[skillFiles[0]].URI != e.URI {
		return nil, errors.New("its SKILL.md is not among its files")
	}
	for p := range files {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			if _, ok := files[dir]; ok {
				return nil, fmt.Errorf("%q is a file and a directory", dir)
			}
		}
	}
	return files, nil
}

// notInURI reports a rune a skill's own URI may not hold: what no URI does,
// and a query or a fragment. The prompt shows that URI as it is.
func notInURI(r rune) bool {
	return r <= ' ' || r >= 0x7f || strings.ContainsRune("<>\"`{}|\\^?#", r)
}

// pathIn is the path under root that uri names, each segment unescaped.
func pathIn(root, uri string) (string, bool) {
	rest, ok := strings.CutPrefix(uri, root+"/")
	if !ok || strings.ContainsAny(rest, "?#") {
		return "", false
	}
	segments := strings.Split(rest, "/")
	for i := range segments {
		seg, err := url.PathUnescape(segments[i])
		if err != nil || strings.ContainsFunc(seg, func(r rune) bool { return r == '/' || unicode.IsControl(r) }) {
			return "", false
		}
		segments[i] = seg
	}
	p := strings.Join(segments, "/")
	return p, p != "." && fs.ValidPath(p)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// frontmatter is a SKILL.md's, as the values JSON has. A date is the text it
// is written as, and so is a number JSON has none for.
func frontmatter(src []byte) (map[string]any, error) {
	front, _, err := splitFrontmatter(src)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(front, &doc); err != nil {
		return nil, err
	}
	datesAsText(&doc)
	var v any
	if err := doc.Decode(&v); err != nil {
		return nil, err
	}
	m, ok := jsonValue(v).(map[string]any)
	if !ok {
		return nil, ErrNotMapping
	}
	return m, nil
}

func datesAsText(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!timestamp" {
		n.Tag = "!!str"
	}
	for _, c := range n.Content {
		datesAsText(c)
	}
}

// jsonValue is a decoded YAML value with nothing in it JSON cannot hold.
func jsonValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k := range v {
			v[k] = jsonValue(v[k])
		}
	case map[any]any:
		m := make(map[string]any, len(v))
		for k := range v {
			m[fmt.Sprint(k)] = jsonValue(v[k])
		}
		return m
	case []any:
		for i := range v {
			v[i] = jsonValue(v[i])
		}
	case float64:
		if _, err := json.Marshal(v); err != nil {
			return fmt.Sprint(v)
		}
	}
	return v
}

// sameJSON reports whether a and b are one value on the wire, where 1 and 1.0
// are.
func sameJSON(a, b any) bool {
	var out [2]any
	for i, v := range []any{a, b} {
		data, err := json.Marshal(v)
		if err != nil || json.Unmarshal(data, &out[i]) != nil {
			return false
		}
	}
	return reflect.DeepEqual(out[0], out[1])
}

// entryFS is the files of an [Entry]. What there is is told from the entry;
// a file is fetched, and checked, each time it is read. A directory is listed
// with ReadDir and cannot be opened.
type entryFS struct {
	ctx   context.Context
	front map[string]any
	files map[string]Resource
	read  func(ctx context.Context, uri string) ([]byte, error)
}

// during returns s with what it fetches bound to ctx.
func (s *Skill) during(ctx context.Context) *Skill {
	f, ok := s.FS.(*entryFS)
	if !ok {
		return s
	}
	bound, files := *s, *f
	files.ctx = ctx
	bound.FS = &files
	return &bound
}

func (f *entryFS) ReadFile(name string) ([]byte, error) {
	r, ok := f.files[name]
	if !ok {
		_, err := f.stat("readfile", name)
		if err == nil {
			err = &fs.PathError{Op: "readfile", Path: name, Err: errors.New("is a directory")}
		}
		return nil, err
	}
	data, err := f.read(f.ctx, r.URI)
	if err != nil {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: err}
	}
	differs := int64(len(data)) != r.Size || digest(data) != r.Digest
	if name == skillFiles[0] && !differs {
		front, err := frontmatter(data)
		differs = err != nil || !sameJSON(front, f.front)
	}
	if differs {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: fmt.Errorf("%w: %s is not what its server listed", ErrSkillChanged, r.URI)}
	}
	return data, nil
}

func (f *entryFS) Stat(name string) (fs.FileInfo, error) { return f.stat("stat", name) }

func (f *entryFS) stat(op, name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	if r, ok := f.files[name]; ok {
		return entryInfo{name: path.Base(name), size: r.Size}, nil
	}
	if name != "." && len(f.children(name)) == 0 {
		return nil, &fs.PathError{Op: op, Path: name, Err: fmt.Errorf("%w: its server lists no such file: %w", ErrSkillChanged, fs.ErrNotExist)}
	}
	return entryInfo{name: path.Base(name), dir: true}, nil
}

func (f *entryFS) ReadDir(name string) ([]fs.DirEntry, error) {
	info, err := f.stat("readdir", name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
	}
	return f.children(name), nil
}

// children are what the directory holds, sorted by name.
func (f *entryFS) children(dir string) []fs.DirEntry {
	found := map[string]fs.DirEntry{}
	for p, r := range f.files {
		if dir != "." {
			var ok bool
			if p, ok = strings.CutPrefix(p, dir+"/"); !ok {
				continue
			}
		}
		name, _, isDir := strings.Cut(p, "/")
		info := entryInfo{name: name, dir: isDir}
		if !isDir {
			info.size = r.Size
		}
		found[name] = fs.FileInfoToDirEntry(info)
	}
	var out []fs.DirEntry
	for _, name := range slices.Sorted(maps.Keys(found)) {
		out = append(out, found[name])
	}
	return out
}

func (f *entryFS) Open(name string) (fs.File, error) {
	data, err := f.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return &entryFile{Reader: bytes.NewReader(data), info: entryInfo{name: path.Base(name), size: int64(len(data))}}, nil
}

// entryInfo is a file or a directory of an entryFS.
type entryInfo struct {
	name string
	size int64
	dir  bool
}

func (i entryInfo) Name() string       { return i.name }
func (i entryInfo) Size() int64        { return i.size }
func (i entryInfo) IsDir() bool        { return i.dir }
func (i entryInfo) ModTime() time.Time { return time.Time{} }
func (i entryInfo) Sys() any           { return nil }
func (i entryInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}

type entryFile struct {
	*bytes.Reader
	info fs.FileInfo
}

func (f *entryFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *entryFile) Close() error               { return nil }
