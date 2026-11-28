package agentskill

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agenttool"
)

// TestReadIsTheToolsRead: a product reads a skill on the person's
// behalf, outside any tool call, and the session must not be able to
// tell that read from the model's by what was served. Catalog.Read and
// the tool are run over the same cases and must agree on the contents,
// the Read and the error.
func TestReadIsTheToolsRead(t *testing.T) {
	const original = "---\nname: deploy\ndescription: Deploys.\nallowed-tools: bash(kubectl:*)\n---\nStep one: the old way.\n"
	fixtures := func(t *testing.T) *Catalog { return fixtureCatalog(t) }
	// edited is a catalogue of one skill, changed on disk after discovery.
	edited := func(edit func(t *testing.T, dir string)) func(t *testing.T) *Catalog {
		return func(t *testing.T) *Catalog {
			t.Helper()
			root := t.TempDir()
			dir := filepath.Join(root, "deploy")
			writeFile(t, filepath.Join(dir, "SKILL.md"), original)
			c, err := DiscoverDirs(root)
			if err != nil {
				t.Fatal(err)
			}
			edit(t, dir)
			return c
		}
	}
	tests := []struct {
		name    string
		catalog func(t *testing.T) *Catalog
		skill   string
		path    string
		opts    []ToolOption
		// wantPath is the path the Read records.
		wantPath    string
		wantChanged bool
		wantErr     string
		wantIs      error
	}{
		{name: "instructions", catalog: fixtures, skill: "pdf-processing"},
		{name: "a file", catalog: fixtures, skill: "pdf-processing", path: "scripts/extract.py", wantPath: "scripts/extract.py"},
		{name: "an image", catalog: fixtures, skill: "pdf-processing", path: "assets/logo.png", wantPath: "assets/logo.png"},
		{name: "the skill file by path", catalog: fixtures, skill: "pdf-processing", path: "SKILL.md"},
		{name: "the skill file in another case", catalog: fixtures, skill: "pdf-processing", path: "Skill.md"},
		{name: "unknown skill", catalog: fixtures, skill: "nope", wantErr: `unknown skill "nope"; available skills: `},
		{name: "unknown path", catalog: fixtures, skill: "pdf-processing", path: "missing.md", wantErr: `skill "pdf-processing" has no file "missing.md"; files: `},
		{name: "invalid path", catalog: fixtures, skill: "pdf-processing", path: "../minimal/SKILL.md", wantErr: "invalid path"},
		{name: "a file over the limit", catalog: fixtures, skill: "pdf-processing", path: "reference.md", opts: []ToolOption{WithMaxBytes(35)}, wantErr: "38 bytes, over the 35 byte limit"},
		{name: "a file under the limit", catalog: fixtures, skill: "pdf-processing", path: "scripts/extract.py", opts: []ToolOption{WithMaxBytes(35)}, wantPath: "scripts/extract.py"},
		{
			name: "frontmatter changed since discovery",
			catalog: edited(func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "SKILL.md"), strings.Replace(original, "bash(kubectl:*)", "bash(*)", 1))
			}),
			skill:       "deploy",
			wantChanged: true,
		},
		{
			name: "skill file gone",
			catalog: edited(func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "SKILL.md")); err != nil {
					t.Fatal(err)
				}
			}),
			skill:   "deploy",
			wantErr: "SKILL.md is gone",
			wantIs:  ErrSkillChanged,
		},
		{
			name: "skill file unparseable",
			catalog: edited(func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: deploy\n")
			}),
			skill:   "deploy",
			wantErr: "frontmatter not properly closed",
			wantIs:  ErrSkillChanged,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tt.catalog(t)
			args, err := json.Marshal(toolArgs{Name: tt.skill, Path: tt.path})
			if err != nil {
				t.Fatal(err)
			}
			res, toolErr := c.Tool(tt.opts...).Execute(context.Background(), agenttool.Call{ID: "c1", Args: args})
			parts, read, err := c.Read(context.Background(), tt.skill, tt.path, tt.opts...)

			if tt.wantErr != "" {
				if err == nil || toolErr == nil {
					t.Fatalf("Read error = %v, tool error = %v; want both to fail", err, toolErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Read error = %q, want it to contain %q", err, tt.wantErr)
				}
				// The tool may frame the handler's error; the text the
				// model reads must still be the one Read returned.
				if !strings.Contains(toolErr.Error(), err.Error()) {
					t.Errorf("tool error = %q, want it to carry Read's %q", toolErr, err)
				}
				if tt.wantIs != nil && (!errors.Is(err, tt.wantIs) || !errors.Is(toolErr, tt.wantIs)) {
					t.Errorf("Read error = %v, tool error = %v; want both to be %v", err, toolErr, tt.wantIs)
				}
				if parts != nil || read != (Read{}) {
					t.Errorf("Read returned %v and %+v beside an error, want nothing", parts, read)
				}
				if res.Details != nil {
					t.Errorf("tool Details = %#v, want none", res.Details)
				}
				return
			}
			if err != nil || toolErr != nil {
				t.Fatalf("Read error = %v, tool error = %v", err, toolErr)
			}
			if len(parts) == 0 || !reflect.DeepEqual(parts, res.Output.Parts) {
				t.Errorf("Read served %v, the tool %v", parts, res.Output.Parts)
			}
			toolRead, ok := res.Details.(Read)
			if !ok {
				t.Fatalf("tool Details = %#v, want a Read", res.Details)
			}
			if read != toolRead {
				t.Errorf("Read = %+v, the tool recorded %+v", read, toolRead)
			}
			if read.Name != tt.skill || read.Path != tt.wantPath || read.FrontmatterChanged != tt.wantChanged {
				t.Errorf("Read = %+v, want name %q, path %q, changed %v", read, tt.skill, tt.wantPath, tt.wantChanged)
			}
			// Who made the read is the recorder's to say.
			if read.By != "" {
				t.Errorf("By = %q, want it left empty", read.By)
			}
		})
	}
}

// A read for the person is not a tool call, so the claim a policy
// decides a call by is not made for it.
func TestReadMakesNoFileClaim(t *testing.T) {
	c := fixtureCatalog(t)
	claimed := false
	claim := WithFileClaim(func(context.Context, *Skill, string) ([]agenttool.FactCall, error) {
		claimed = true
		return nil, errors.New("a claim that cannot be made")
	})
	parts, read, err := c.Read(context.Background(), "minimal", "", claim)
	if err != nil {
		t.Fatal(err)
	}
	if claimed {
		t.Error("Read made the file claim")
	}
	plain, want, err := c.Read(context.Background(), "minimal", "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parts, plain) || read != want {
		t.Errorf("with the option Read returned %v and %+v, without it %v and %+v", parts, read, plain, want)
	}
}

// TestReadBy: By is the one field that tells a read made for the person
// from the model's. A record written before the field existed has no
// such key, so the model's read must still marshal without one.
func TestReadBy(t *testing.T) {
	tests := []struct {
		name string
		by   string
		want string
	}{
		{name: "the model's read", by: "", want: `{"name":"minimal","location":"/skills/minimal/SKILL.md","bytes":3,"sha256":"ab"}`},
		{name: "a read for the person", by: ByUser, want: `{"name":"minimal","location":"/skills/minimal/SKILL.md","bytes":3,"sha256":"ab","by":"user"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			read := Read{Name: "minimal", Location: "/skills/minimal/SKILL.md", Bytes: 3, SHA256: "ab", By: tt.by}
			rec, err := agenttool.RecordOf(read)
			if err != nil {
				t.Fatal(err)
			}
			if rec.NS != RecordNS {
				t.Errorf("namespace = %q, want %q", rec.NS, RecordNS)
			}
			if string(rec.Data) != tt.want {
				t.Errorf("recorded %s, want %s", rec.Data, tt.want)
			}
			var back Read
			if err := json.Unmarshal(rec.Data, &back); err != nil {
				t.Fatal(err)
			}
			if back != read {
				t.Errorf("read back %+v, want %+v", back, read)
			}
		})
	}
}
