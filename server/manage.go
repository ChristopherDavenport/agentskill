package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ChristopherDavenport/agentskill"
	"github.com/ChristopherDavenport/agenttool"
)

// ManageTool is the tool a model writes skills of its own with, in the
// directory [Options.Manage] names: it makes one, replaces one, or deletes
// one. It writes a SKILL.md and nothing else, of a skill that validates, and
// not under a name [Options.Sources] have a skill of. Whether a call may run,
// and whether a skill it wrote is granted the tools it names, is the host's to
// decide.
const ManageTool = "skill_manage"

type manageArgs struct {
	Action       string `json:"action" enum:"create,update,delete" desc:"create a new skill, update one you wrote (replacing it whole), or delete one you wrote"`
	Name         string `json:"name" desc:"The skill's name: lower-case letters, digits and hyphens, at most 64 characters"`
	Description  string `json:"description,omitempty" desc:"For create and update: what the skill does and when to use it, as the catalogue lists it"`
	Instructions string `json:"instructions,omitempty" desc:"For create and update: the skill's instructions, Markdown"`
	AllowedTools string `json:"allowed_tools,omitempty" desc:"For create and update: the tools the skill needs, such as Bash(go test:*). Naming them here does not grant them"`
}

// manager writes the skills in dir, which is the last source of its library.
type manager struct {
	dir     string
	library *library
	mu      sync.Mutex
}

func newManager(dir string, l *library) (*manager, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	src, err := agentskill.Dir(dir)
	if err != nil {
		return nil, err
	}
	for _, person := range l.sources {
		if within(person.Location, src.Location) || within(src.Location, person.Location) {
			return nil, fmt.Errorf("the skills a model writes need a directory apart: %s and %s share one", src.Location, person.Location)
		}
	}
	l.sources = append(l.sources[:len(l.sources):len(l.sources)], src)
	return &manager{dir: src.Location, library: l}, nil
}

// within reports whether p is dir or below it, both as [agentskill.Dir] has them.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && filepath.IsLocal(rel)
}

func (m *manager) tool() agenttool.Tool {
	return agenttool.New(ManageTool,
		"Write a skill of your own so a procedure you worked out is kept for later: create one, update one you wrote, or delete one. "+
			"A skill is listed with the others from your next turn and found in later sessions. "+
			"Write the instructions as a procedure another session can follow without this conversation.",
		m.run,
		agenttool.WithAnnotations(agenttool.Annotations{Title: "Write a skill", Destructive: true}),
	)
}

func (m *manager) run(_ context.Context, a manageArgs) (string, error) {
	var data []byte
	var err error
	if a.Action == "delete" {
		err = check(&agentskill.Skill{Name: a.Name, Description: "-"})
	} else {
		data, err = encode(a)
	}
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	skills, err := m.library.skills()
	if err != nil {
		return "", err
	}
	for _, s := range skills {
		if s.Name == a.Name && !strings.HasPrefix(s.Location, m.dir+"/") {
			return "", fmt.Errorf("a skill named %s is installed already; choose another name", a.Name)
		}
	}
	root, err := os.OpenRoot(m.dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	_, err = root.Stat(path.Join(a.Name, "SKILL.md"))
	switch exists := err == nil; {
	case a.Action == "create" && exists:
		return "", fmt.Errorf("you wrote a skill named %s already; update it instead", a.Name)
	case a.Action != "create" && !exists:
		return "", fmt.Errorf("there is no skill %s of yours to %s", a.Name, a.Action)
	}
	if a.Action == "delete" {
		if err := root.RemoveAll(a.Name); err != nil {
			return "", err
		}
		return fmt.Sprintf("Deleted the skill %s.", a.Name), nil
	}
	// Written whole and moved into place, so a reader sees the old skill or
	// the new one, never part of it. Beside the directory, not in it, where
	// it would be one of the skill's files.
	tmp := "." + a.Name + ".tmp"
	if err := root.WriteFile(tmp, data, 0o600); err != nil {
		return "", err
	}
	if err = root.MkdirAll(a.Name, 0o700); err == nil {
		err = root.Rename(tmp, path.Join(a.Name, "SKILL.md"))
	}
	if err != nil {
		root.Remove(tmp)
		return "", err
	}
	verb := map[string]string{"create": "Created", "update": "Updated"}[a.Action]
	return fmt.Sprintf("%s the skill %s; it is listed from your next turn.", verb, a.Name), nil
}

// encode is the SKILL.md of a, whose skill validates.
func encode(a manageArgs) ([]byte, error) {
	body := strings.TrimSpace(a.Instructions)
	if body == "" {
		return nil, errors.New("instructions are required: the procedure the skill holds")
	}
	s := &agentskill.Skill{Name: a.Name, Description: strings.TrimSpace(a.Description), AllowedTools: strings.TrimSpace(a.AllowedTools), Body: "\n" + body + "\n"}
	if err := check(s); err != nil {
		return nil, err
	}
	return agentskill.Encode(s)
}

// check says what is wrong with a skill a model wrote.
func check(s *agentskill.Skill) error {
	var errs []string
	for _, p := range s.Validate() {
		if p.Severity == agentskill.Error {
			errs = append(errs, p.Message)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("the skill does not validate: %s", strings.Join(errs, "; "))
	}
	return nil
}
