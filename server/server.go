// Package server serves Agent Skills over MCP: the skills extension,
// io.modelcontextprotocol/skills, over directories fixed when the server is
// made. A host of the extension lists the skills with their files' digests and
// fetches a file when its model reads it; agentskill's FromEntry is a host's
// side of it.
//
// The server reads its directories at each request and keeps nothing. Which
// skills a model is shown, whether their text is trusted, and what their
// allowed-tools grant are the host's to decide.
//
// The command agentskill-mcp serves directories over stdio.
package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ChristopherDavenport/agentskill"
	"github.com/ChristopherDavenport/agenttool/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The extension, by the name a server declares it under, and its methods.
const (
	Extension  = "io.modelcontextprotocol/skills"
	ListMethod = "skills/list"
	GetMethod  = "skills/get"
)

// ListParams are those of skills/list.
type ListParams struct {
	sdk.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

// ListResult is the answer to skills/list.
type ListResult struct {
	sdk.ResultBase
	sdk.Cacheable
	ResultType string             `json:"resultType"`
	NextCursor string             `json:"nextCursor,omitempty"`
	Skills     []agentskill.Entry `json:"skills"`
}

// GetParams are those of skills/get: the URI of a skill's SKILL.md.
type GetParams struct {
	sdk.ParamsBase
	URI string `json:"uri"`
}

// GetResult is the answer to skills/get.
type GetResult struct {
	sdk.ResultBase
	sdk.Cacheable
	ResultType string           `json:"resultType"`
	Skill      agentskill.Entry `json:"skill"`
}

// Options is what a server serves.
type Options struct {
	// Sources are where the skills are. A skill is served at
	// skill://<name>, or skill://<Qualifier>/<name> where its source has a
	// Qualifier. Of two skills at one URI the first is served. One that cannot
	// be served is left out of the listing, and skills/get of its URI says why.
	// So is one in the directory of another that has a different file at one of
	// its URIs, which would then name two.
	Sources []agentskill.Source
	// Manage, when set, is a directory whose skills are served after those
	// of Sources, and in which the tool skill_manage writes: see [ManageTool].
	// It is made when there is none, for its owner alone. It may not be, hold or
	// lie in the directory of one of Sources, whose skills are a person's.
	//
	// Any client of the server may write there: the server asks nobody, and
	// whether a model's call may run is its host's to decide.
	Manage string
	// LeftOut, when set, is told of each skill there is and is not served, where
	// it is and why, once for as long as that stays so. It may be called from
	// several goroutines at once.
	LeftOut func(error)
}

// New returns an MCP server of the skills in o. It says of what it gives that
// it is not to be kept: what is read next is what is there then.
//
// It does not declare directoryRead. Every skill it serves is listed with all
// its files, so a host has nothing to learn from resources/directory/read.
func New(name, version string, o Options) (*sdk.Server, error) {
	l := &library{sources: o.Sources, leftOut: o.LeftOut}
	caps := &sdk.ServerCapabilities{Resources: &sdk.ResourceCapabilities{}}
	caps.AddExtension(Extension, map[string]any{})
	s := sdk.NewServer(&sdk.Implementation{Name: name, Version: version}, &sdk.ServerOptions{Capabilities: caps})
	if o.Manage != "" {
		m, err := newManager(o.Manage, l)
		if err != nil {
			return nil, fmt.Errorf("agentskill server: %w", err)
		}
		if err := mcpserver.AddTools(s, m.tool()); err != nil {
			return nil, err
		}
	}
	if _, err := l.skills(); err != nil {
		return nil, fmt.Errorf("agentskill server: %w", err)
	}
	s.AddResourceTemplate(&sdk.ResourceTemplate{
		URITemplate: "skill://{+path}",
		Name:        "skill",
		Description: "A file of a skill, by the URI skills/list gives.",
	}, l.read)
	return s, errors.Join(
		sdk.AddReceivingCustomMethod(s, ListMethod, l.list),
		sdk.AddReceivingCustomMethod(s, GetMethod, l.get))
}

// fresh is how long an answer holds: no time, and for who asked alone, since
// the skills are files somebody may be writing.
var fresh = sdk.Cacheable{CacheScope: "private"}

type library struct {
	sources []agentskill.Source
	leftOut func(error)
	// told is what leftOut was last told of each place that is still left out.
	told sync.Map
}

// sourcesAt stands for the sources as a place that can be left out.
const sourcesAt = "a directory of skills"

// now are the skills there are now, for an answer. A client is not told where on
// this machine a source is that cannot be read; leftOut is.
func (l *library) now() ([]skill, error) {
	skills, err := l.skills()
	if err != nil {
		l.leave(sourcesAt, err)
		return nil, errors.New("the skills cannot be read now")
	}
	l.told.Delete(sourcesAt)
	return skills, nil
}

// leave says that the skill at location is left out.
func (l *library) leave(location string, why any) {
	text := fmt.Sprintf("%s is not served: %v", location, why)
	if last, _ := l.told.Swap(location, text); last != text && l.leftOut != nil {
		l.leftOut(errors.New(text))
	}
}

// skill is one skill there is and the URI of its directory.
type skill struct {
	*agentskill.Skill
	root string
}

// skills finds the skills there are now.
func (l *library) skills() ([]skill, error) {
	var out []skill
	seen := map[string]bool{}
	for _, src := range l.sources {
		cat, err := agentskill.Discover(src)
		if err != nil {
			return nil, err
		}
		// One shadowed here bears another's name, which only one of the two
		// may: Entry decides which, by the directory.
		for _, s := range append(cat.Skills, cat.Shadowed...) {
			delete(cat.Problems, s.Location)
			root := "skill://" + (&url.URL{Path: path.Join(src.Qualifier, s.DirName)}).EscapedPath()
			if !seen[root] {
				seen[root] = true
				out = append(out, skill{s, root})
			}
		}
		for location, ps := range cat.Problems {
			l.leave(location, ps[0].Message)
		}
	}
	return out, nil
}

// entry is s as it is listed among skills.
func (s skill) entry(skills []skill) (agentskill.Entry, error) {
	e, err := s.Entry(s.root)
	if err != nil {
		return e, err
	}
	for _, outer := range skills {
		if !strings.HasPrefix(s.root, outer.root+"/") {
			continue
		}
		o, err := outer.Entry(outer.root)
		if err != nil {
			continue
		}
		for _, r := range o.Resources {
			if slices.ContainsFunc(e.Resources, func(own agentskill.Resource) bool { return own.URI == r.URI && own != r }) {
				return e, fmt.Errorf("the skill at %s has another file at %s", o.URI, r.URI)
			}
		}
	}
	return e, nil
}

func (l *library) list(_ context.Context, _ *sdk.ServerSession, p *ListParams) (*ListResult, error) {
	if p != nil && p.Cursor != "" {
		return nil, invalid("the skills are listed whole: there is no cursor %q", p.Cursor)
	}
	skills, err := l.now()
	if err != nil {
		return nil, err
	}
	out := &ListResult{Cacheable: fresh, ResultType: "complete", Skills: []agentskill.Entry{}}
	for _, s := range skills {
		e, err := s.entry(skills)
		if err != nil {
			l.leave(s.Location, err)
			continue
		}
		l.told.Delete(s.Location)
		out.Skills = append(out.Skills, e)
	}
	return out, nil
}

func (l *library) get(_ context.Context, _ *sdk.ServerSession, p *GetParams) (*GetResult, error) {
	if p == nil || p.URI == "" {
		return nil, invalid("%s takes the uri of a skill's SKILL.md", GetMethod)
	}
	skills, err := l.now()
	if err != nil {
		return nil, err
	}
	for _, s := range skills {
		if p.URI != s.root+"/SKILL.md" {
			continue
		}
		e, err := s.entry(skills)
		if err != nil {
			return nil, invalid("The skill at %s is not served: %v", p.URI, err)
		}
		return &GetResult{Cacheable: fresh, ResultType: "complete", Skill: e}, nil
	}
	return nil, invalid("No skill is served at %s", p.URI)
}

// read gives a file of a skill whose entry lists it: of the innermost, when one
// skill's directory is in another's.
func (l *library) read(_ context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
	uri := req.Params.URI
	skills, err := l.now()
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(skills, func(a, b skill) int { return len(b.root) - len(a.root) })
	for _, s := range skills {
		rest, ok := strings.CutPrefix(uri, s.root+"/")
		if !ok {
			continue
		}
		e, err := s.entry(skills)
		if err != nil || !slices.ContainsFunc(e.Resources, func(r agentskill.Resource) bool { return r.URI == uri }) {
			continue
		}
		name, err := url.PathUnescape(rest)
		if err != nil {
			return nil, err
		}
		data, err := fs.ReadFile(s.FS, name)
		if err != nil {
			return nil, sdk.ResourceNotFoundError(uri) // gone since it was listed
		}
		c := &sdk.ResourceContents{URI: uri, MIMEType: mediaType(name, data)}
		if utf8.Valid(data) {
			c.Text = string(data)
		} else {
			c.Blob = data
		}
		return &sdk.ReadResourceResult{Cacheable: fresh, Contents: []*sdk.ResourceContents{c}}, nil
	}
	return nil, sdk.ResourceNotFoundError(uri)
}

// mediaType does not ask the machine, whose table differs from another's.
func mediaType(name string, data []byte) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown":
		return "text/markdown"
	case ".json":
		return "application/json"
	}
	return http.DetectContentType(data)
}

func invalid(format string, args ...any) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}
