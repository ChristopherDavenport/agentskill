package agentskill

import (
	"fmt"
	"strings"
)

// ToolRule is one token of allowed-tools: a tool name, or a name with
// a specifier in parentheses, "Bash(git:*)". The specifier's syntax
// belongs to the product; the rule keeps it as a string, spaces and
// nested parentheses included, as in "Bash(git add *)" and
// "Edit(./Finance (2024)/**)".
type ToolRule struct {
	Tool string
	// Spec is the text inside the parentheses, "" when the token has
	// no parentheses at all. A token whose parentheses are empty does
	// not parse; see [Skill.Rules].
	Spec string
}

// String returns the token as it was written.
func (r ToolRule) String() string {
	if r.Spec == "" {
		return r.Tool
	}
	return r.Tool + "(" + r.Spec + ")"
}

// Matches reports whether the rule names the tool. The specifier is
// not consulted; a host that interprets it checks Spec itself.
func (r ToolRule) Matches(toolName string) bool { return r.Tool == toolName }

// Rules parses AllowedTools into one [ToolRule] per token. Tokens are
// separated by ASCII whitespace (space, tab, line feed, vertical tab,
// form feed, carriage return) outside parentheses, so a specifier may hold
// spaces; unbalanced parentheses are an error, because the token
// cannot then be delimited. An empty field yields no rules and no
// error.
//
// A token that opens a specifier and supplies none, "Bash()", or whose
// specifier is the bare carve-out "Bash(!)", is an error rather than a
// rule, as agentpolicy's parser of the same grammar refuses both. An
// empty specifier would otherwise be indistinguishable from the bare
// token "Bash", which grants every call of the tool, so the narrowest
// thing a skill can write would arrive as the widest grant there is.
//
// A skill of a server ([Skill.Server]) yields no rules, whatever it asks for: a
// server grants nothing on this machine. A host that will have a server's
// skills grant what they name parses AllowedTools with [ParseRules].
func (s *Skill) Rules() ([]ToolRule, error) {
	if s.Server != "" {
		return nil, nil
	}
	return ParseRules(s.AllowedTools)
}

// ParseRules parses the value of an allowed-tools field, as [Skill.Rules]
// does.
func ParseRules(allowedTools string) ([]ToolRule, error) {
	tokens, err := splitRules(allowedTools)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return nil, nil
	}
	rules := make([]ToolRule, 0, len(tokens))
	for _, tok := range tokens {
		r, err := parseRule(tok)
		if err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// isSpace reports whether r separates tokens: the six ASCII whitespace
// characters and no other, as agentpolicy's grammar says. A no-break
// space or any other Unicode space is part of a token, so text pasted
// from a rendered page reads as one unknown tool name rather than as
// two tools, and both parsers grant the same thing.
func isSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	}
	return false
}

// splitRules cuts the field at whitespace outside parentheses. A
// closing parenthesis with no open one, or an open one never closed,
// is reported with the token it belongs to.
func splitRules(s string) ([]string, error) {
	var tokens []string
	depth, start := 0, -1
	for i, r := range s {
		if depth == 0 && isSpace(r) {
			if start >= 0 {
				tokens = append(tokens, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
		switch r {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return nil, unmatched(s[start : i+1])
			}
			depth--
		}
	}
	if depth != 0 {
		return nil, unmatched(s[start:])
	}
	if start >= 0 {
		tokens = append(tokens, s[start:])
	}
	return tokens, nil
}

func unmatched(tok string) error {
	return fmt.Errorf("allowed-tools token %q: unmatched parenthesis", tok)
}

// parseRule reads one token: the tool name, then optionally a
// specifier that runs from the first open parenthesis to the one
// matching it, which must end the token.
func parseRule(tok string) (ToolRule, error) {
	open := strings.IndexByte(tok, '(')
	if open < 0 {
		if strings.ContainsRune(tok, ')') {
			return ToolRule{}, unmatched(tok)
		}
		return ToolRule{Tool: tok}, nil
	}
	if open == 0 {
		return ToolRule{}, fmt.Errorf("allowed-tools token %q: missing tool name", tok)
	}
	depth := 0
	for i := open; i < len(tok); i++ {
		switch tok[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				if i != len(tok)-1 {
					return ToolRule{}, fmt.Errorf("allowed-tools token %q: text after the specifier", tok)
				}
				spec := tok[open+1 : i]
				switch spec {
				case "":
					return ToolRule{}, fmt.Errorf("allowed-tools token %q: empty specifier", tok)
				case "!":
					return ToolRule{}, fmt.Errorf("allowed-tools token %q: empty carve-out", tok)
				}
				return ToolRule{Tool: tok[:open], Spec: spec}, nil
			}
		}
	}
	return ToolRule{}, unmatched(tok)
}
