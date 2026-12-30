package agentskill

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// skillFiles are the names of the skill file, in order of preference.
// The reference reader accepts the lowercase spelling too.
var skillFiles = []string{"SKILL.md", "skill.md"}

// ErrNoSkillFile is returned by [Load] when the root of the file system
// holds no SKILL.md.
//
//lint:ignore ST1005 mirrors the reference validator's wording
var ErrNoSkillFile = errors.New("Missing required file: SKILL.md")

// Load reads the skill at the root of fsys: its SKILL.md, parsed with
// [Parse], attached to fsys so [Skill.Files] and [Skill.Open] reach the
// resource files. location names the skill directory for the prompt;
// the skill's Location is it joined with the name of the skill file,
// and its DirName is its last element, so a name that does not match
// the directory is reported. An empty location leaves DirName empty
// and the match unchecked.
//
// A malformed SKILL.md fails to load. A well-formed one with a bad name
// loads, and [Skill.Validate] says what is wrong, so a product can list
// a broken skill and say why rather than make it vanish.
func Load(fsys fs.FS, location string) (*Skill, error) {
	file, src, err := readSkillFile(fsys)
	if err != nil {
		return nil, err
	}
	s, err := Parse(src)
	if err != nil {
		return nil, err
	}
	s.FS = fsys
	// Parse succeeded, so the fence splits.
	s.file = file
	s.front, _, _ = splitFrontmatter(src)
	s.Location = joinLocation(location, file)
	s.DirName = baseName(location)
	return s, nil
}

// LoadDir is [Load] over the directory, with the absolute, symlink
// resolved path as the location and the [Dir] guard on its files.
func LoadDir(dir string) (*Skill, error) {
	src, err := Dir(dir)
	if err != nil {
		return nil, err
	}
	return Load(src.FS, src.Location)
}

// readSkillFile returns the name of the skill file, as it is spelled at
// the root of fsys, and its contents.
//
// The name is taken from the directory listing rather than from the name
// the read succeeded under. On a case-insensitive file system — APFS and
// HFS+ on macOS, NTFS on Windows — reading "SKILL.md" succeeds against a
// file that is really named "skill.md", and reporting the probe back
// would put a spelling in Location that does not exist on a
// case-sensitive host. The listing is exact everywhere.
//
// An fs.FS need not implement ReadDir, so a source that cannot be listed
// falls back to probing; there the probed name is the best available.
func readSkillFile(fsys fs.FS) (string, []byte, error) {
	if entries, err := fs.ReadDir(fsys, "."); err == nil {
		name, ok := listedSkillFile(entries)
		if !ok {
			return "", nil, ErrNoSkillFile
		}
		src, err := readFile(fsys, name, MaxEntryBytes)
		if err != nil {
			return "", nil, fmt.Errorf("agentskill: read %s: %w", name, err)
		}
		return name, src, nil
	}
	for _, name := range skillFiles {
		src, err := readFile(fsys, name, MaxEntryBytes)
		if err == nil {
			return name, src, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", nil, fmt.Errorf("agentskill: read %s: %w", name, err)
		}
	}
	return "", nil, ErrNoSkillFile
}

// readFile reads a file of at most max bytes. What it is, and its size, are
// asked first: to open a pipe is to wait for whoever writes to it.
func readFile(fsys fs.FS, name string, max int64) ([]byte, error) {
	info, err := fs.Stat(fsys, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: name, Err: errors.New("is not a regular file")}
	}
	if info.Size() > max {
		return nil, errTooLarge
	}
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(data)) > max {
		err = errTooLarge
	}
	return data, err
}

// listedSkillFile returns the name of the skill file among a
// directory's entries, compared exactly and preferring the uppercase
// spelling, so the answer does not depend on the host's case policy.
func listedSkillFile(entries []fs.DirEntry) (string, bool) {
	for _, name := range skillFiles {
		for _, e := range entries {
			if !e.IsDir() && e.Name() == name {
				return name, true
			}
		}
	}
	return "", false
}

// misnamedSkillFile returns a file among a directory's entries whose
// name is SKILL.md in another case than either spelling the format
// accepts, such as Skill.md.
func misnamedSkillFile(entries []fs.DirEntry) (string, bool) {
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(e.Name(), skillFiles[0]) && !slices.Contains(skillFiles, e.Name()) {
			return e.Name(), true
		}
	}
	return "", false
}

// joinLocation appends elem to a location with a forward slash, which
// serves file paths and URLs alike. An empty location yields elem.
func joinLocation(location, elem string) string {
	if location == "" {
		return elem
	}
	return strings.TrimSuffix(location, "/") + "/" + elem
}

// baseName is the last element of a location, "" for an empty one.
func baseName(location string) string {
	if location == "" {
		return ""
	}
	base := path.Base(strings.TrimSuffix(filepath.ToSlash(location), "/"))
	if base == "." || base == "/" {
		return ""
	}
	return base
}

// Files lists every file in the skill's tree except the skill file
// itself, as fs paths relative to the skill's root, sorted. A skill
// with no FS has no files.
//
// Only regular files are listed, a symlink when it stats as one, so the list
// holds only what [Skill.Open] can serve. A pipe, a link the source refuses, as
// [Dir] refuses one leading outside, a dangling link and a link to a
// directory, which the walk does not enter, are left out.
func (s *Skill) Files() ([]string, error) {
	files, err := s.list(math.MaxInt)
	if err != nil {
		return nil, fmt.Errorf("agentskill: list files of %s: %w", s.Location, err)
	}
	return files, nil
}

// list is [Skill.Files], given up on once there are more than most. Its error does
// not say where the skill is, which a caller of a server is not to know.
func (s *Skill) list(most int) ([]string, error) {
	if s.FS == nil {
		return nil, nil
	}
	var files []string
	err := fs.WalkDir(s.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if isSkillFile(p) {
			return nil
		}
		mode := d.Type()
		if mode&fs.ModeSymlink != 0 {
			info, err := fs.Stat(s.FS, p)
			if err != nil {
				return nil
			}
			mode = info.Mode()
		}
		if !mode.IsRegular() {
			return nil
		}
		if len(files) == most {
			return errTooMany
		}
		files = append(files, p)
		return nil
	})
	sort.Strings(files)
	return files, err
}

// isSkillFile reports whether p is the skill file at the root.
func isSkillFile(p string) bool {
	for _, name := range skillFiles {
		if p == name {
			return true
		}
	}
	return false
}

// Open opens a file in the skill's tree. name must satisfy
// fs.ValidPath, which refuses "..", absolute paths and empty elements,
// so nothing outside the tree can be named.
func (s *Skill) Open(name string) (fs.File, error) {
	if s.FS == nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return s.FS.Open(name)
}

// Dir is the [Source] for a local directory: os.DirFS over the
// directory, with its absolute, symlink resolved path as the location,
// so the prompt shows what skills-ref shows. The directory must exist.
//
// Dir adds the one guard os.DirFS lacks: a path that resolves through a
// symlink to somewhere outside the directory is refused with
// [ErrOutside], because a local skill tree may be user-installed and a
// link to /etc inside it must not be readable through the tool. That
// includes a skill directory that is itself a link elsewhere; add the
// link's target as its own Dir source instead.
func Dir(dir string) (Source, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Source{}, fmt.Errorf("agentskill: %w", err)
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return Source{}, fmt.Errorf("agentskill: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return Source{}, fmt.Errorf("agentskill: %w", err)
	}
	if !info.IsDir() {
		return Source{}, fmt.Errorf("agentskill: %s: not a directory", dir)
	}
	return Source{FS: dirFS(root), Location: root}, nil
}

// ErrOutside is the error of a [Dir] file whose path resolves, through
// a symlink, to a place outside the directory.
var ErrOutside = errors.New("path resolves outside the directory")

// dirFS is the files of the directory it names. A path is resolved, and the
// place it leads to opened under an [os.Root], so that a link swapped in
// between leads nowhere else.
type dirFS string

func (d dirFS) Open(name string) (fs.File, error) {
	return inRoot(d, "open", name, func(root *os.Root, p string) (fs.File, error) { return root.Open(p) })
}

func (d dirFS) ReadFile(name string) ([]byte, error) {
	return inRoot(d, "readfile", name, (*os.Root).ReadFile)
}

func (d dirFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return inRoot(d, "readdir", name, func(root *os.Root, p string) ([]fs.DirEntry, error) {
		return fs.ReadDir(root.FS(), filepath.ToSlash(p))
	})
}

func (d dirFS) Stat(name string) (fs.FileInfo, error) {
	return inRoot(d, "stat", name, (*os.Root).Stat)
}

func inRoot[T any](d dirFS, op, name string, do func(*os.Root, string) (T, error)) (none T, err error) {
	p, err := d.resolve(op, name)
	if err != nil {
		return none, err
	}
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return none, err
	}
	defer root.Close()
	return do(root, p)
}

// resolve is where in the directory name leads, or an error for an invalid path
// and one that leads outside. A path that does not exist is itself, so that the
// call made with it returns the usual not-exist error.
func (d dirFS) resolve(op, name string) (string, error) {
	if !fs.ValidPath(name) {
		return "", &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	name = filepath.FromSlash(name)
	real, err := filepath.EvalSymlinks(filepath.Join(string(d), name))
	if errors.Is(err, fs.ErrNotExist) {
		return name, nil
	}
	if err != nil {
		return "", &fs.PathError{Op: op, Path: name, Err: err}
	}
	p, err := filepath.Rel(string(d), real)
	if err != nil || !filepath.IsLocal(p) {
		return "", &fs.PathError{Op: op, Path: name, Err: ErrOutside}
	}
	return p, nil
}

var (
	_ fs.ReadFileFS = dirFS("")
	_ fs.ReadDirFS  = dirFS("")
	_ fs.StatFS     = dirFS("")
)
