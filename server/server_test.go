package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentskill"
	"github.com/ChristopherDavenport/agentskill/server"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// write puts files under a new directory.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, files)
	return dir
}

func put(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func md(name, rest string) string {
	return "---\nname: " + name + "\ndescription: Does " + name + "\n" + rest + "---\nDo " + name + ".\n"
}

func source(t *testing.T, dir, qualifier string) agentskill.Source {
	t.Helper()
	src, err := agentskill.Dir(dir)
	if err != nil {
		t.Fatal(err)
	}
	src.Qualifier = qualifier
	return src
}

// dial connects a client of the extension to a server of o.
func dial(t *testing.T, o server.Options) *sdk.ClientSession {
	t.Helper()
	s, err := server.New("skills", "1", o)
	if err != nil {
		t.Fatal(err)
	}
	here, there := sdk.NewInMemoryTransports()
	if _, err := s.Connect(t.Context(), there, nil); err != nil {
		t.Fatal(err)
	}
	c := sdk.NewClient(&sdk.Implementation{Name: "host", Version: "1"}, nil)
	if err := errors.Join(
		sdk.AddSendingCustomMethod[*server.ListParams, *server.ListResult](c, server.ListMethod),
		sdk.AddSendingCustomMethod[*server.GetParams, *server.GetResult](c, server.GetMethod)); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), here, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func list(t *testing.T, cs *sdk.ClientSession) *server.ListResult {
	t.Helper()
	res, err := sdk.CallCustomMethod[*server.ListParams, *server.ListResult](t.Context(), cs, server.ListMethod, &server.ListParams{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func get(t *testing.T, cs *sdk.ClientSession, uri string) (*server.GetResult, error) {
	t.Helper()
	return sdk.CallCustomMethod[*server.GetParams, *server.GetResult](t.Context(), cs, server.GetMethod, &server.GetParams{URI: uri})
}

func uris(res *server.ListResult) []string {
	var out []string
	for _, e := range res.Skills {
		out = append(out, e.URI)
	}
	return out
}

func reader(cs *sdk.ClientSession) func(context.Context, string) ([]byte, error) {
	return func(ctx context.Context, uri string) ([]byte, error) {
		res, err := cs.ReadResource(ctx, &sdk.ReadResourceParams{URI: uri})
		if err != nil {
			return nil, err
		}
		if c := res.Contents[0]; c.Blob != nil {
			return c.Blob, nil
		}
		return []byte(res.Contents[0].Text), nil
	}
}

func refused(err error) bool {
	var wire *jsonrpc.Error
	return errors.As(err, &wire) && wire.Code == jsonrpc.CodeInvalidParams
}

// A host that knows nothing of the server's directory has the skill, whole.
func TestAHostHasTheSkills(t *testing.T) {
	const binary = "\x00\xff\xfe binary"
	first := write(t, map[string]string{
		"git/SKILL.md": md("git", "license: MIT\n"), "git/references/a b.md": "# A\r\n", "git/logo.bin": binary, "git/nested/SKILL.md": md("nested", ""),
		"git-lfs/SKILL.md": md("git-lfs", ""), // its name begins with the other's
		"notes.txt":        "not a skill", "empty/x": "",
	})
	second := write(t, map[string]string{"refunds/SKILL.md": md("refunds", "")})
	cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, first, ""), source(t, second, "acme/billing")}})

	caps := cs.InitializeResult().Capabilities
	if settings, ok := caps.Extensions[server.Extension].(map[string]any); !ok || len(settings) != 0 || caps.Resources == nil {
		t.Errorf("capabilities %+v", caps)
	}
	res := list(t, cs)
	if got := uris(res); !slices.Equal(got, []string{"skill://git/SKILL.md", "skill://git-lfs/SKILL.md", "skill://acme/billing/refunds/SKILL.md"}) {
		t.Fatalf("listed %q", got)
	}
	if res.ResultType != "complete" || res.CacheScope != "private" || res.TTLMs != 0 || res.NextCursor != "" {
		t.Errorf("result %+v", res)
	}
	var skills []*agentskill.Skill
	for _, e := range res.Skills {
		one, err := get(t, cs, e.URI)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(one.Skill)
		if string(a) != string(b) || one.ResultType != "complete" || one.CacheScope != "private" {
			t.Errorf("got %s as %+v, listed as %s", e.URI, one, a)
		}
		s, err := agentskill.FromEntry("docs", e, reader(cs))
		if err != nil {
			t.Fatal(err)
		}
		skills = append(skills, s)
	}
	cat, err := agentskill.Discover(agentskill.Source{Location: "docs", Qualifier: "docs", Skills: skills})
	if err != nil {
		t.Fatal(err)
	}
	parts, _, err := cat.Read(t.Context(), "git", "")
	if err != nil {
		t.Fatal(err)
	}
	text, _ := json.Marshal(parts)
	for _, want := range []string{"Do git.", "references/a b.md (5 bytes)", "nested/SKILL.md", "logo.bin"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the skill reads %s, want %q", text, want)
		}
	}
	for name, want := range map[string]string{"references/a b.md": "# A\r\n", "logo.bin": binary} {
		f, err := skills[0].Open(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		data := make([]byte, 100)
		n, _ := f.Read(data)
		if string(data[:n]) != want {
			t.Errorf("%s = %q", name, data[:n])
		}
	}
	md, err := cs.ReadResource(t.Context(), &sdk.ReadResourceParams{URI: "skill://git/SKILL.md"})
	if err != nil || md.Contents[0].MIMEType != "text/markdown" || md.CacheScope != "private" {
		t.Errorf("SKILL.md read as %+v, %v", md, err)
	}
}

// The error for what is not there is the protocol's, and what is outside a
// skill cannot be read by any spelling.
func TestWhatIsNotServedIsRefused(t *testing.T) {
	dir := write(t, map[string]string{"git/SKILL.md": md("git", ""), "git/references/a.md": "a", "secret/key": "s", "top": "s"})
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "git", "passwd")); err != nil {
		t.Skip(err)
	}
	cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, dir, "")}})
	for _, uri := range []string{"skill://docx/SKILL.md", "skill://git", "skill://git/references/a.md", "skill://git/nothing", "", "skill://secret/SKILL.md"} {
		if _, err := get(t, cs, uri); !refused(err) {
			t.Errorf("get %q: %v", uri, err)
		}
	}
	for _, uri := range []string{
		"skill://git", "skill://git/", "skill://git/references", "skill://git/nothing", "skill://git/passwd", "skill://secret/key", "skill://top",
		"skill://git/../secret/key", "skill://git/%2e%2e/secret/key", "skill://git/..%2Fsecret%2Fkey", "skill://git//SKILL.md", "file:///etc/passwd",
	} {
		if _, err := cs.ReadResource(t.Context(), &sdk.ReadResourceParams{URI: uri}); !refused(err) {
			t.Errorf("read %q: %v", uri, err)
		}
	}
	_, err := sdk.CallCustomMethod[*server.ListParams, *server.ListResult](t.Context(), cs, server.ListMethod, &server.ListParams{Cursor: "2"})
	if !refused(err) {
		t.Errorf("a cursor nobody gave: %v", err)
	}
}

// What is on disk now is what is served, and a host that holds an older entry
// is told.
func TestTheServerKeepsNothing(t *testing.T) {
	dir := write(t, map[string]string{"git/SKILL.md": md("git", "")})
	cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, dir, "")}})
	s, err := agentskill.FromEntry("docs", list(t, cs).Skills[0], reader(cs))
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, map[string]string{"git/SKILL.md": md("git", "") + "And more.\n", "docx/SKILL.md": md("docx", "")})
	if _, err := s.Instructions(); !errors.Is(err, agentskill.ErrSkillChanged) {
		t.Errorf("the skill changed: %v", err)
	}
	if got := uris(list(t, cs)); !slices.Equal(got, []string{"skill://docx/SKILL.md", "skill://git/SKILL.md"}) {
		t.Errorf("listed %q", got)
	}
}

// A skill that is not served does not vanish: asking for it says why, though not
// where it is, and the program is told that too, once.
func TestWhatIsNotListedIsToldWhenAsked(t *testing.T) {
	files := map[string]string{
		"git/SKILL.md": md("git", "") + strings.Repeat("\n", 600), "bad/SKILL.md": "no frontmatter", "other/SKILL.md": md("git", ""),
		"big/SKILL.md": md("big", ""), "big/data": strings.Repeat("x", agentskill.MaxEntryBytes), "lower/skill.md": md("lower", ""), "many/SKILL.md": md("many", ""),
	}
	for i := range agentskill.MaxEntryFiles {
		files["many/"+strconv.Itoa(i)] = ""
	}
	first, second := write(t, files), write(t, map[string]string{"git/SKILL.md": md("git", "")})
	told := map[string]string{}
	cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, first, ""), source(t, second, "")}, LeftOut: func(err error) {
		rest, _ := strings.CutPrefix(err.Error(), first+"/")
		name, why, _ := strings.Cut(rest, "/")
		told[name] += why + "\n"
	}})
	for range 2 {
		if got := uris(list(t, cs)); !slices.Equal(got, []string{"skill://git/SKILL.md"}) {
			t.Errorf("listed %q", got)
		}
	}
	for name, want := range map[string]string{"other": "must match", "big": "over the", "lower": "named SKILL.md", "many": "more files than", "bad": "frontmatter"} {
		if got := told[name]; strings.Count(got, "\n") != 1 || !strings.Contains(got, want) {
			t.Errorf("of %s the program was told %q, want one line with %q", name, got, want)
		}
		if name == "bad" {
			want = "No skill is served"
		}
		if _, err := get(t, cs, "skill://"+name+"/SKILL.md"); !refused(err) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), first) {
			t.Errorf("get %s: %v, want %q and not where it is", name, err, want)
		}
	}
	if len(told) != 5 {
		t.Errorf("the program was told %q", told)
	}
}

// A skill's directory may be in another's, whose files are then its own too. Each
// is found by its own URI, and a file by the skill that has it. One that would give
// a URI of the outer skill a second meaning is left out.
func TestASkillInAnothersDirectory(t *testing.T) {
	outer := write(t, map[string]string{"a/SKILL.md": md("a", ""), "a/b/SKILL.md": md("b", ""), "a/b/only.md": "outer's"})
	for _, tt := range []struct {
		name   string
		inner  string
		listed []string
		reads  map[string]string
	}{
		{"the same files", filepath.Join(outer, "a"), []string{"skill://a/SKILL.md", "skill://a/b/SKILL.md"}, map[string]string{"b/SKILL.md": md("b", ""), "b/only.md": "outer's"}},
		{"files beside them", write(t, map[string]string{"b/SKILL.md": md("b", ""), "b/more.md": "inner's"}), []string{"skill://a/SKILL.md", "skill://a/b/SKILL.md"},
			map[string]string{"b/only.md": "outer's", "b/more.md": "inner's"}},
		{"another file at one URI", write(t, map[string]string{"b/SKILL.md": md("b", "license: MIT\n"), "b/more.md": "inner's"}), []string{"skill://a/SKILL.md"},
			map[string]string{"b/SKILL.md": md("b", ""), "b/only.md": "outer's", "b/more.md": ""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The inner one's source first: which is outer is the URI's to say.
			cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, tt.inner, "a"), source(t, outer, "")}})
			got := uris(list(t, cs))
			slices.Sort(got)
			if !slices.Equal(got, tt.listed) {
				t.Errorf("listed %q, want %q", got, tt.listed)
			}
			for _, uri := range []string{"skill://a/SKILL.md", "skill://a/b/SKILL.md"} {
				got, err := get(t, cs, uri)
				if listed := slices.Contains(tt.listed, uri); listed && (err != nil || got.Skill.URI != uri) || !listed && !refused(err) {
					t.Errorf("get %s: %+v, %v, want it served: %v", uri, got, err, listed)
				}
			}
			for name, want := range tt.reads {
				if got, err := reader(cs)(t.Context(), "skill://a/"+name); string(got) != want || (err == nil) != (want != "") {
					t.Errorf("read %s: %q, %v, want %q", name, got, err, want)
				}
			}
		})
	}
}

// A pipe has no end to read to, so it is no file of a skill.
func TestAPipeDoesNotHoldTheServer(t *testing.T) {
	dir := write(t, map[string]string{"git/SKILL.md": md("git", ""), "pipe/x": ""})
	for _, p := range []string{"git/pipe", "pipe/SKILL.md"} {
		if err := exec.Command("mkfifo", filepath.Join(dir, p)).Run(); err != nil {
			t.Skip(err)
		}
	}
	if err := os.Symlink("pipe", filepath.Join(dir, "git", "link")); err != nil {
		t.Fatal(err)
	}
	cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, dir, "")}})
	res := list(t, cs)
	if len(res.Skills) != 1 || len(res.Skills[0].Resources) != 1 {
		t.Errorf("listed %+v", res.Skills)
	}
	if _, err := reader(cs)(t.Context(), "skill://git/pipe"); !refused(err) {
		t.Errorf("read of the pipe: %v", err)
	}
}

// A client is not told where a directory is that can no longer be read, the
// program is, and a fault that comes back is told again.
func TestASourceThatGoesAwayIsNotNamedToTheClient(t *testing.T) {
	dir := write(t, map[string]string{"git/SKILL.md": md("git", "")})
	var told []string
	cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, dir, "")}, LeftOut: func(err error) { told = append(told, err.Error()) }})
	for n := 1; n <= 2; n++ {
		if err := os.Rename(dir, dir+"-away"); err != nil {
			t.Fatal(err)
		}
		_, err := get(t, cs, "skill://git/SKILL.md")
		_, rerr := reader(cs)(t.Context(), "skill://git/SKILL.md")
		for _, err := range []error{err, rerr} {
			if err == nil || !strings.Contains(err.Error(), "cannot be read now") || strings.Contains(err.Error(), dir) {
				t.Errorf("the client was told %v", err)
			}
		}
		if len(told) != n || !strings.Contains(told[n-1], dir) {
			t.Errorf("the program was told %q, want the directory, %d times", told, n)
		}
		if err := os.Rename(dir+"-away", dir); err != nil {
			t.Fatal(err)
		}
		if got := uris(list(t, cs)); len(got) != 1 {
			t.Errorf("listed %q once it is back", got)
		}
	}
}

func TestASourceThatIsNotThereIsAnError(t *testing.T) {
	dir := write(t, nil)
	src := source(t, dir, "")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := server.New("skills", "1", server.Options{Sources: []agentskill.Source{src}}); err == nil {
		t.Error("a server of a directory that is gone")
	}
}
