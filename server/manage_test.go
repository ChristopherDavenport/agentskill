package server_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentskill"
	"github.com/ChristopherDavenport/agentskill/server"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func manage(t *testing.T, cs *sdk.ClientSession, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: server.ManageTool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*sdk.TextContent).Text, !res.IsError
}

func TestAModelWritesASkill(t *testing.T) {
	installed := write(t, map[string]string{"git/SKILL.md": md("git", "")})
	dir := filepath.Join(t.TempDir(), "a", "learned")
	cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, installed, "team")}, Manage: dir})
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory: %v, %v", info, err)
	}
	args := func(action, name string, more ...string) map[string]any {
		m := map[string]any{"action": action, "name": name}
		for i := 0; i < len(more); i += 2 {
			m[more[i]] = more[i+1]
		}
		return m
	}
	full := []string{"description", "Retries", "instructions", "Do it.", "allowed_tools", "Bash(go test:*)"}
	for _, tt := range []struct {
		args map[string]any
		ok   bool
		says string
	}{
		{args("update", "retry", full...), false, "no skill retry of yours"},
		{args("delete", "retry"), false, "no skill retry of yours"},
		{args("create", "retry"), false, "instructions are required"},
		{args("create", "retry", "instructions", "x"), false, "description"},
		{args("create", "../retry", full...), false, "invalid characters"},
		{args("delete", "../learned"), false, "invalid characters"},
		{args("delete", ""), false, "name"},
		{args("create", "Retry", full...), false, "lowercase"},
		{args("create", "retry", "description", "d", "instructions", "x", "allowed_tools", "Bash()"), false, "Bash()"},
		{args("create", "git", full...), false, "installed already"},
		{args("create", "retry", full...), true, "Created"},
		{args("create", "retry", full...), false, "update it instead"},
		{args("update", "retry", "description", "Retries", "instructions", "Do it twice."), true, "Updated"},
	} {
		text, ok := manage(t, cs, tt.args)
		if ok != tt.ok || !strings.Contains(text, tt.says) {
			t.Errorf("%v = %q, %v; want %q", tt.args, text, ok, tt.says)
		}
	}
	res := list(t, cs)
	if got := uris(res); !slices.Equal(got, []string{"skill://team/git/SKILL.md", "skill://retry/SKILL.md"}) {
		t.Fatalf("listed %q", got)
	}
	s, err := agentskill.FromEntry("learned", res.Skills[1], reader(cs))
	if err != nil {
		t.Fatal(err)
	}
	if text, err := s.Instructions(); err != nil || !strings.Contains(text, "Do it twice.") || !strings.Contains(text, "files: none") || s.AllowedTools != "" {
		t.Errorf("the skill reads %q, %v, tools %q", text, err, s.AllowedTools)
	}
	if info, err := os.Stat(filepath.Join(dir, "retry", "SKILL.md")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v, %v", info, err)
	}
	if text, ok := manage(t, cs, args("delete", "retry")); !ok || !strings.Contains(text, "Deleted") {
		t.Errorf("delete = %q", text)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("left %v, %v", left, err)
	}
}

// A link in the directory does not lead a write out of it.
func TestAModelsSkillStaysInItsDirectory(t *testing.T) {
	outside := write(t, map[string]string{"SKILL.md": md("away", "")})
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "away")); err != nil {
		t.Skip(err)
	}
	cs := dial(t, server.Options{Manage: dir})
	for _, action := range []string{"create", "update"} {
		if text, ok := manage(t, cs, map[string]any{"action": action, "name": "away", "description": "d", "instructions": "x"}); ok {
			t.Errorf("%s = %q", action, text)
		}
	}
	if data, err := os.ReadFile(filepath.Join(outside, "SKILL.md")); err != nil || string(data) != md("away", "") {
		t.Errorf("outside holds %q, %v", data, err)
	}
}

// A model may delete what it wrote, so it writes in no directory of a person's.
func TestAModelsDirectoryIsApart(t *testing.T) {
	dir := write(t, map[string]string{"git/SKILL.md": md("git", "")})
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip(err)
	}
	for _, theirs := range []string{dir, link, filepath.Join(dir, "learned"), filepath.Dir(dir)} {
		if _, err := server.New("skills", "1", server.Options{Sources: []agentskill.Source{source(t, dir, "")}, Manage: theirs}); err == nil || !strings.Contains(err.Error(), "a directory apart") {
			t.Errorf("a model writes in %s: %v", theirs, err)
		}
	}
	dial(t, server.Options{Sources: []agentskill.Source{source(t, dir, "")}, Manage: dir + "-learned"})
}

func TestWithoutManageThereIsNoTool(t *testing.T) {
	cs := dial(t, server.Options{Sources: []agentskill.Source{source(t, write(t, nil), "")}})
	if caps := cs.InitializeResult().Capabilities; caps.Tools != nil {
		t.Errorf("tools %+v", caps.Tools)
	}
}
