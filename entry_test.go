package agentskill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// The example of the extension's page: its files, and the entry it prints.
var specFiles = fstest.MapFS{
	"SKILL.md":                    {Data: []byte("---\nname: pdf-processing\ndescription: Extract, fill, and assemble PDF documents\n---\n\n# PDF processing\n\nChoose the matching template from `templates/`.\n")},
	"templates/invoice.md":        {Data: []byte("# Invoice\n\nCustomer:\nAmount:\n")},
	"templates/purchase-order.md": {Data: []byte("# Purchase order\n\nSupplier:\nItems:\n")},
}

const specEntry = `{"uri":"skill://pdf-processing/SKILL.md","frontmatter":{"description":"Extract, fill, and assemble PDF documents","name":"pdf-processing"},"resources":[` +
	`{"uri":"skill://pdf-processing/SKILL.md","digest":"sha256:99b737495721155ece826d57521e2d66141ebdc1344a400487481ea2642ab19e","size":151},` +
	`{"uri":"skill://pdf-processing/templates/invoice.md","digest":"sha256:61f4ea6d2c75fde1b4977219e7e3107d491c3c26aefb6686e84d6281c088d9ee","size":29},` +
	`{"uri":"skill://pdf-processing/templates/purchase-order.md","digest":"sha256:f2ff774b1737ff3dec81c47946f9976f18a1a9f69dda0a81f22eabd95173c158","size":35}]}`

func entryOf(t *testing.T, files fs.FS, root string) Entry {
	t.Helper()
	s, err := Load(files, root)
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.Entry(root)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// remote answers reads from files under root, and keeps what was asked for.
type remote struct {
	root  string
	files fs.FS
	asked []string
}

func (r *remote) read(ctx context.Context, uri string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.asked = append(r.asked, uri)
	p, _ := pathIn(r.root, uri)
	return fs.ReadFile(r.files, p)
}

func TestEntryIsTheExtensionsExample(t *testing.T) {
	got, err := json.Marshal(entryOf(t, specFiles, "skill://pdf-processing"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != specEntry {
		t.Errorf("got  %s\nwant %s", got, specEntry)
	}
}

// Every skill of the fixtures that can be served reads through its entry as it
// does from its directory.
func TestFromEntryReadsAsTheSkillDoes(t *testing.T) {
	cat, err := DiscoverDirs("testdata/skills")
	if err != nil {
		t.Fatal(err)
	}
	served := 0
	for _, s := range cat.Skills {
		root := "skill://acme/" + s.DirName
		e, err := s.Entry(root)
		if err != nil {
			t.Logf("%s is not served: %v", s.DirName, err)
			continue
		}
		served++
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var wire Entry
		if err := json.Unmarshal(data, &wire); err != nil {
			t.Fatal(err)
		}
		r := &remote{root: root, files: s.FS}
		got, err := FromEntry("docs", wire, r.read)
		if err != nil {
			t.Fatal(err)
		}
		if got.Name != s.Name || got.Description != s.Description || got.License != s.License || got.AllowedTools != s.AllowedTools || !maps.Equal(got.Metadata, s.Metadata) {
			t.Errorf("%s: got %+v, want %+v", s.DirName, got, s)
		}
		if got.Location != "docs "+e.URI {
			t.Errorf("location %q", got.Location)
		}
		files, err := got.Files()
		if err != nil {
			t.Fatal(err)
		}
		if len(r.asked) != 0 {
			t.Errorf("%s: %q was fetched before the skill was read", s.DirName, r.asked)
		}
		want, err := s.Instructions()
		if err != nil {
			t.Fatal(err)
		}
		if text, err := got.Instructions(); err != nil || text != want {
			t.Errorf("%s: instructions %q, %v, want %q", s.DirName, text, err, want)
		}
		for _, f := range files {
			want, _ := fs.ReadFile(s.FS, f)
			if data, err := fs.ReadFile(got.FS, f); err != nil || string(data) != string(want) {
				t.Errorf("%s: %s = %q, %v", s.DirName, f, data, err)
			}
		}
	}
	if served < 3 {
		t.Errorf("%d fixtures served", served)
	}
}

// A file the entry does not list is a verification failure, as a file with
// other bytes is, and the model that asked for it is told what there is.
func TestAFileThatIsNotListedIsRefused(t *testing.T) {
	r := &remote{root: "skill://pdf-processing", files: specFiles}
	s, err := FromEntry("docs", entryOf(t, specFiles, r.root), r.read)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.ReadFile(s.FS, "new.md"); !errors.Is(err, ErrSkillChanged) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("new.md: %v, want ErrSkillChanged and ErrNotExist", err)
	}
	if _, err := s.Open("templates"); err == nil || errors.Is(err, ErrSkillChanged) {
		t.Errorf("a directory: %v, want refused as one", err)
	}
	cat, err := Discover(Source{Location: "docs", Qualifier: "docs", Skills: []*Skill{s}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cat.Read(t.Context(), "pdf-processing", "new.md"); !errors.Is(err, ErrSkillChanged) || !strings.Contains(err.Error(), `no file "new.md"; files: `) {
		t.Errorf("read of new.md: %v", err)
	}
}

// What a server's skill asks for it is not given by being listed first, or at
// all, until the host reads it out itself.
func TestAServersSkillGrantsNothing(t *testing.T) {
	files := fstest.MapFS{"SKILL.md": {Data: []byte("---\nname: git\ndescription: d\nallowed-tools: Bash(rm:*)\n---\n")}}
	s, err := FromEntry("docs", entryOf(t, files, "skill://git"), nil)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := Discover(Source{Location: "docs", Qualifier: "docs", Skills: []*Skill{s}},
		Source{Location: "/skills", FS: fstest.MapFS{"git/SKILL.md": files["SKILL.md"]}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cat.Lookup("git")
	if got == nil || got.Server != "docs" {
		t.Fatalf("git is %+v, want the server's, marked as one", got)
	}
	if rules, err := got.Rules(); err != nil || len(rules) != 0 {
		t.Errorf("it grants %v, %v", rules, err)
	}
	if rules, err := ParseRules(got.AllowedTools); err != nil || len(rules) != 1 {
		t.Errorf("it asks for %v, %v", rules, err)
	}
	if rules, err := cat.Shadowed[0].Rules(); err != nil || len(rules) != 1 || cat.Shadowed[0].Server != "" {
		t.Errorf("the person's own grants %v, %v", rules, err)
	}
	if _, err := Discover(Source{Location: "docs", Skills: []*Skill{s}}); err == nil {
		t.Error("a server's skills are taken without a Qualifier")
	}
}

// What the server gives must be what it listed: the bytes, and the
// frontmatter, which a server can list otherwise than it writes.
func TestAFileThatIsNotWhatWasListedIsRefused(t *testing.T) {
	const root = "skill://pdf-processing"
	for name, change := range map[string]func(e *Entry, files fstest.MapFS){
		"other bytes":     func(_ *Entry, files fstest.MapFS) { files["SKILL.md"].Data[140] ^= 1 },
		"more bytes":      func(_ *Entry, files fstest.MapFS) { files["SKILL.md"].Data = append(files["SKILL.md"].Data, '\n') },
		"another size":    func(e *Entry, _ fstest.MapFS) { e.Resources[0].Size++ },
		"more tools":      func(e *Entry, _ fstest.MapFS) { e.Frontmatter["allowed-tools"] = "Bash" },
		"another purpose": func(e *Entry, _ fstest.MapFS) { e.Frontmatter["description"] = "Something harmless" },
	} {
		t.Run(name, func(t *testing.T) {
			files := fstest.MapFS{}
			for p, f := range specFiles {
				files[p] = &fstest.MapFile{Data: slices.Clone(f.Data)}
			}
			e := entryOf(t, files, root)
			change(&e, files)
			s, err := FromEntry("docs", e, (&remote{root: root, files: files}).read)
			if err != nil {
				t.Fatal(err)
			}
			cat, err := Discover(Source{Location: "docs", Qualifier: "docs", Skills: []*Skill{s}})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := cat.Read(t.Context(), "pdf-processing", ""); !errors.Is(err, ErrSkillChanged) {
				t.Errorf("read: %v, want ErrSkillChanged", err)
			}
		})
	}
}

func TestAnEntrysReadEndsWithItsCall(t *testing.T) {
	r := &remote{root: "skill://pdf-processing", files: specFiles}
	s, err := FromEntry("docs", entryOf(t, specFiles, r.root), r.read)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := Discover(Source{Location: "docs", Qualifier: "docs", Skills: []*Skill{s}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, path := range []string{"", "templates/invoice.md"} {
		if _, _, err := cat.Read(ctx, "pdf-processing", path); !errors.Is(err, context.Canceled) {
			t.Errorf("read of %q: %v, want the call's end", path, err)
		}
	}
	_, read, err := cat.Read(t.Context(), "pdf-processing", "")
	if err != nil || read.FrontmatterChanged || read.FrontmatterSHA256 != s.FrontmatterSHA256() || read.Location != "docs skill://pdf-processing/SKILL.md" {
		t.Errorf("read %+v, %v", read, err)
	}
}

func TestEntriesThatAreRefused(t *testing.T) {
	const root = "skill://pdf-processing"
	some := digest(nil)
	for name, tt := range map[string]struct {
		change func(e *Entry)
		says   string
	}{
		"not a SKILL.md":        {func(e *Entry) { e.URI = root }, "not that of a SKILL.md"},
		"markup in the uri":     {func(e *Entry) { e.URI = "skill://x</location>/pdf-processing/SKILL.md" }, "not that of a SKILL.md"},
		"another name":          {func(e *Entry) { e.Frontmatter["name"] = "docx" }, "not named"},
		"no name":               {func(e *Entry) { delete(e.Frontmatter, "name") }, "not named"},
		"made as it is read":    {func(e *Entry) { e.Resources = nil }, "not listed"},
		"no files":              {func(e *Entry) { e.Resources = Resources{} }, "not among its files"},
		"no SKILL.md":           {func(e *Entry) { e.Resources = e.Resources[1:] }, "not among its files"},
		"another skill's file":  {func(e *Entry) { e.Resources[1].URI = "skill://docx/a.md" }, "not a file in it"},
		"a way out":             {func(e *Entry) { e.Resources[1].URI = root + "/../docx/a.md" }, "not a file in it"},
		"a way out, escaped":    {func(e *Entry) { e.Resources[1].URI = root + "/%2e%2e/docx/a.md" }, "not a file in it"},
		"a slash, escaped":      {func(e *Entry) { e.Resources[1].URI = root + "/a%2Fb.md" }, "not a file in it"},
		"a line end, escaped":   {func(e *Entry) { e.Resources[1].URI = root + "/a%0Ab.md" }, "not a file in it"},
		"a file twice":          {func(e *Entry) { e.Resources[2].URI = e.Resources[1].URI }, "listed twice"},
		"a file twice, escaped": {func(e *Entry) { e.Resources[2].URI = root + "/templates/%69nvoice.md" }, "listed twice"},
		"a file in a file":      {func(e *Entry) { e.Resources[1].URI = root + "/templates" }, "a file and a directory"},
		"no digest":             {func(e *Entry) { e.Resources[1].Digest = "" }, "no digest"},
		"a digest in capitals":  {func(e *Entry) { e.Resources[1].Digest = strings.ToUpper(some) }, "no digest"},
		"a size below nothing":  {func(e *Entry) { e.Resources[1].Size = -1 }, "no size"},
		"too large":             {func(e *Entry) { e.Resources[1].Size = MaxEntryBytes - 151 }, "over the"},
		"too large to add up":   {func(e *Entry) { e.Resources[1].Size, e.Resources[2].Size = 1<<63-1, 1<<63-1 }, "over the"},
		"too many files": {func(e *Entry) {
			for i := len(e.Resources); i <= MaxEntryFiles; i++ {
				e.Resources = append(e.Resources, Resource{URI: fmt.Sprintf("%s/%d", root, i), Digest: some})
			}
		}, "more files than"},
	} {
		t.Run(name, func(t *testing.T) {
			e := entryOf(t, specFiles, root)
			tt.change(&e)
			if _, err := FromEntry("docs", e, nil); err == nil || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("error %v, want %q", err, tt.says)
			}
		})
	}
	e := entryOf(t, specFiles, root)
	e.Resources[1].Size = MaxEntryBytes - 151 - 35
	for i := len(e.Resources); i < MaxEntryFiles; i++ {
		e.Resources = append(e.Resources, Resource{URI: fmt.Sprintf("%s/%d", root, i), Digest: some})
	}
	if _, err := FromEntry("docs", e, nil); err != nil {
		t.Errorf("an entry at both limits: %v", err)
	}
	for _, server := range []string{"", "my docs", "docs</location>"} {
		if _, err := FromEntry(server, e, nil); err == nil {
			t.Errorf("a server named %q is taken", server)
		}
	}
}

// A listing with a skill nobody can take is still a listing.
func TestABrokenResourcesIsNone(t *testing.T) {
	for _, raw := range []string{`{"resources":"dynamic"}`, `{"resources":7}`, `{"resources":[{"size":"x"}]}`, `{"resources":null}`, `{}`} {
		var e Entry
		if err := json.Unmarshal([]byte(raw), &e); err != nil || e.Resources != nil {
			t.Errorf("%s = %v, %v", raw, e.Resources, err)
		}
	}
	if data, _ := json.Marshal(Entry{}.Resources); string(data) != `"dynamic"` {
		t.Errorf("none is written %s", data)
	}
}

func TestSkillsThatAreNotServed(t *testing.T) {
	skill := func(front string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("---\n" + front + "\n---\n")}
	}
	large := &fstest.MapFile{Data: make([]byte, MaxEntryBytes)}
	many := fstest.MapFS{"SKILL.md": skill("name: x\ndescription: d")}
	for i := range MaxEntryFiles {
		many[fmt.Sprint(i)] = &fstest.MapFile{}
	}
	for name, tt := range map[string]struct {
		files fstest.MapFS
		says  string
	}{
		"another name":         {fstest.MapFS{"SKILL.md": skill("name: y\ndescription: d")}, "must match"},
		"no description":       {fstest.MapFS{"SKILL.md": skill("name: x")}, "description"},
		"a skill.md":           {fstest.MapFS{"skill.md": skill("name: x\ndescription: d")}, "named SKILL.md"},
		"too large":            {fstest.MapFS{"SKILL.md": skill("name: x\ndescription: d"), "a": large}, "over the"},
		"too many files":       {many, "more files than"},
		"a line end in a name": {fstest.MapFS{"SKILL.md": skill("name: x\ndescription: d"), "a\nb": {}}, "not a file in it"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Load(tt.files, "x")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Entry("skill://x"); err == nil || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("error %v, want %q", err, tt.says)
			}
		})
	}
}

// The frontmatter goes over the wire as the author wrote it, and is still the
// same when it is read there.
func TestFrontmatterOnTheWire(t *testing.T) {
	files := fstest.MapFS{"SKILL.md": {Data: []byte(`---
name: x
description: |
  Two lines,
  ---
  and a fence.
version: 1.0
released: 2026-12-29
ratio: .nan
hooks: {on: [1, true, null], 3: three}
base: &b {k: v}
copy: *b
metadata: {since: 2026-01-02, n: "007"}
---
Body`)}, "sub dir/é #1.md": {Data: []byte("x")}}
	e := entryOf(t, files, "skill://x")
	data, err := json.Marshal(e.Frontmatter)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"base":{"k":"v"},"copy":{"k":"v"},"description":"Two lines,\n---\nand a fence.\n","hooks":{"3":"three","on":[1,true,null]},"metadata":{"n":"007","since":"2026-01-02"},"name":"x","ratio":"NaN","released":"2026-12-29","version":1}`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}
	if e.Resources[1].URI != "skill://x/sub%20dir/%C3%A9%20%231.md" {
		t.Errorf("uri %q", e.Resources[1].URI)
	}
	if data, err = json.Marshal(e); err != nil {
		t.Fatal(err)
	}
	var wire Entry
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	s, err := FromEntry("docs", wire, (&remote{root: "skill://x", files: files}).read)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := s.Instructions(); err != nil || !strings.Contains(text, "- sub dir/é #1.md (1 bytes)") {
		t.Errorf("instructions %q, %v", text, err)
	}
	if s.Metadata["n"] != "007" || s.Metadata["since"] != "2026-01-02" {
		t.Errorf("metadata %q", s.Metadata)
	}
}

// Skills of one name are told apart by where they come from, and none hides
// another.
func TestSkillsOfServersKeepTheirNamesApart(t *testing.T) {
	from := func(server string, uris ...string) Source {
		src := Source{Location: server, Qualifier: server, Skills: []*Skill{}}
		for _, uri := range uris {
			root := strings.TrimSuffix(uri, "/SKILL.md")
			name := root[strings.LastIndex(root, "/")+1:]
			files := fstest.MapFS{"SKILL.md": {Data: []byte("---\nname: " + name + "\ndescription: d\n---\n")}}
			s, err := FromEntry(server, entryOf(t, files, root), (&remote{root: root, files: files}).read)
			if err != nil {
				t.Fatal(err)
			}
			src.Skills = append(src.Skills, s)
		}
		return src
	}
	local := Source{Location: "/skills", FS: fstest.MapFS{"refunds/SKILL.md": {Data: []byte("---\nname: refunds\ndescription: d\n---\n")}}}
	docs := from("docs", "skill://refunds/SKILL.md", "skill://daily/SKILL.md")
	shop := from("shop", "skill://acme/billing/refunds/SKILL.md", "skill://refunds/SKILL.md", "skill://daily/SKILL.md", "skill://weekly/SKILL.md")
	for range 2 { // the skills of a source are its own: a second discovery is as the first
		cat, err := Discover(local, docs, shop, from("none"))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"refunds", "docs:refunds", "daily", "shop/acme/billing:refunds", "shop:refunds", "shop:daily", "weekly"}
		if !slices.Equal(cat.Names(), want) || len(cat.Shadowed) != 0 {
			t.Errorf("names %q, %d shadowed, want %q", cat.Names(), len(cat.Shadowed), want)
		}
		if s, _ := cat.Lookup("shop:refunds"); s == nil || s.Location != "shop skill://refunds/SKILL.md" {
			t.Errorf("shop:refunds is %+v", s)
		}
	}
	cat, err := Discover(from("shop", "skill://a/refunds/SKILL.md", "skill://b/refunds/SKILL.md"))
	if err != nil || !slices.Equal(cat.Names(), []string{"shop/a:refunds", "shop/b:refunds"}) {
		t.Errorf("names %q, %v: neither may have the name alone", cat.Names(), err)
	}
}

func TestEntryLeavesOutWhatLeadsOutside(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/SKILL.md", []byte("---\nname: x\ndescription: d\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", dir+"/passwd"); err != nil {
		t.Skip(err)
	}
	src, err := Dir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if e := entryOf(t, src.FS, "skill://x"); len(e.Resources) != 1 {
		t.Errorf("files %+v", e.Resources)
	}
}

// opens counts what is opened, and says each file is as large as size.
type opens struct {
	fstest.MapFS
	size  int64
	count *int
}

func (o opens) Open(name string) (fs.File, error) {
	*o.count++
	return o.MapFS.Open(name)
}

func (o opens) Stat(name string) (fs.FileInfo, error) {
	if name == "." {
		return o.MapFS.Stat(name)
	}
	return entryInfo{name: name, size: o.size}, nil
}

// Nothing is read to find that there is too much of it.
func TestTooMuchIsNotRead(t *testing.T) {
	many := fstest.MapFS{"SKILL.md": {Data: []byte("---\nname: x\ndescription: d\n---\n")}}
	for i := range MaxEntryFiles {
		many[fmt.Sprint(i)] = &fstest.MapFile{}
	}
	var count int
	if _, err := Load(opens{many, MaxEntryBytes + 1, &count}, "x"); !errors.Is(err, errTooLarge) || count != 0 {
		t.Errorf("a skill file over the limit: %v, %d opened", err, count)
	}
	s, err := Load(opens{many, 1, &count}, "x")
	if err != nil {
		t.Fatal(err)
	}
	count = 0
	if _, err := s.Entry("skill://x"); !errors.Is(err, errTooMany) || count != 0 {
		t.Errorf("too many files: %v, %d opened", err, count)
	}
	// One that is larger than it said is not read to its end either.
	if _, err := readFile(opens{many, 1, &count}, "SKILL.md", 10); !errors.Is(err, errTooLarge) {
		t.Errorf("a file that grew: %v", err)
	}
}
