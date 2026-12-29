package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRunServesTheDirectories(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x", "SKILL.md"), []byte("---\nname: x\ndescription: d\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(dir, "broken"), fstest.MapFS{"SKILL.md": {Data: []byte("no frontmatter")}}); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	here, there := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- run(t.Context(), []string{"-dir", dir, "-manage", filepath.Join(t.TempDir(), "learned")}, there, &stderr)
	}()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "host", Version: "1"}, nil).Connect(t.Context(), here, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, uri := range []string{"skill://x/SKILL.md"} {
		if _, err := cs.ReadResource(t.Context(), &sdk.ReadResourceParams{URI: uri}); err != nil {
			t.Errorf("%s: %v", uri, err)
		}
	}
	if tools, err := cs.ListTools(t.Context(), nil); err != nil || len(tools.Tools) != 1 {
		t.Errorf("tools %+v, %v", tools, err)
	}
	cs.Close()
	if err := <-done; err != nil {
		t.Errorf("run: %v", err)
	}
	if got := stderr.String(); strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "agentskill-mcp: "+filepath.Join(dir, "broken")) {
		t.Errorf("standard error holds %q, want one line of the skill that is broken", got)
	}
}

func TestRunRefuses(t *testing.T) {
	for _, args := range [][]string{nil, {"-dir", filepath.Join(t.TempDir(), "none")}, {"-manage", t.TempDir(), "more"}} {
		if err := run(t.Context(), args, nil, io.Discard); err == nil {
			t.Errorf("%q runs", args)
		}
	}
}
