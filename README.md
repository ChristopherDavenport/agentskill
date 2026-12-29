# agentskill

The [Agent Skills](https://agentskills.io/specification) format for Go
agents over Open Responses: skills loaded, validated and rendered into
the text a product puts in its instructions, plus the `skill` tool
through which the model reads a skill's body and files. The
[AGENTS.md](https://agents.md/) convention, loaded up front rather
than on use, is the separate
[agentsmd](https://github.com/ChristopherDavenport/agentsmd) module.

A skill is read through `fs.FS`, so it can come from a directory, an
embedded bundle, an archive or an adapter over a remote store, and the
model reaches every level of it through one tool rather than through a
local read tool that may not exist.

```go
catalog, err := agentskill.DiscoverDirs(".dax/skills", filepath.Join(home, ".dax", "skills"))
if err != nil {
	return err
}
for location, problems := range catalog.Problems {
	log.Printf("%s: %v", location, problems) // broken skills are listed, not hidden
}

cfg := agentturn.Config{
	Instructions: catalog.Prompt() + "\n\n" + catalog.Usage(),
	Tools:        []agenttool.Tool{catalog.Tool()},
}
```

`Prompt` renders the `<available_skills>` block byte for byte as the
reference `skills-ref to-prompt` does for the same directories. It
renders the skills the model can use: a skill with no name to call it
by, or no description to choose it from, is loaded and reported in
`Problems` but is neither listed nor served, since an entry the model
cannot follow costs tokens on every turn. The tool serves the other
two levels of progressive disclosure: called with a name it returns
the body and the list of files; called with a name and a path it
returns the file, text as text and an image as an image part. Each
read sets a `Read` as the result's `Details`, which a recorder writes
under `agentskill.RecordNS`: the name, the `SKILL.md` behind it, the
path served and a sha256 of the bytes, so a session can say which
skill that was and a replay serving other bytes is detectable.
`Skill.Instructions` returns the text a read of the instructions
serves, so a product can compute that digest itself, and
`Skill.FrontmatterSHA256` the digest of the frontmatter its
`allowed-tools` came from, recorded on each read too: an approval
bound to both covers what the model reads and what it is granted. The
tool reads the skill file at each call, so an edited body is served
as it now is. Edited frontmatter takes effect only when the product
discovers again; until then the read says the catalogue is stale.
`Catalog.Read` is the same read outside a tool call, for a product
that reads a skill on the person's behalf: it returns what the tool
would serve and the same `Read`, which the product records with `By`
set to `ByUser`.

The tool reads any file in a skill's tree, and a skill's tree is
wherever its source points: a project's skills directory that links
into the workspace makes the workspace's `.env` a skill file. A
product that holds such reads to its own rules builds the tool with
`WithFileClaim(fn)`. The tool then makes agenttool's facts claim
(`agenttool.Factual`), and a policy can decide the read before it
happens. The claim for a call is the call itself, followed by what `fn`
returns for the file the call would serve. That file is the skill file
as loaded for a read of the instructions, and the path otherwise. The
claim and the call resolve the skill and the path in one place, so the
file claimed is the file served. A call the tool refuses before
reading anything, an unknown skill or an invalid path, claims the call
itself alone. `agenttool.Wrap` forwards the claim.

## Skills

- `Load(fsys, location)` reads the `SKILL.md` at the root of any
  `fs.FS`; `LoadDir` does it for a directory; `Parse` reads bytes.
- `Validate` reports every rule of the specification as a `Problem`,
  with the reference validator's verdicts and wording, and warns on a
  body over 500 lines. A malformed file fails to load, a repeated
  frontmatter key included; a valid file with a bad name loads and says
  what is wrong.
- `Discover(sources...)` walks each source's direct children; the
  first skill with a given name wins, as PATH resolves a command. A
  source with a `Qualifier` lists a skill of a taken name as
  `<qualifier>:<name>`, as Claude Code lists a nested or plugin skill,
  rather than shadowing it. A skill with no name or description claims
  no name, and two sources may not share a `Location`.
  `Catalog.Listed` is the subset the prompt renders and the tool
  serves, and `Lookup` and `Names` agree with it.
- `Dir(path)` is the source for a local directory, with one guard
  `os.DirFS` lacks: a symlink resolving outside the directory is
  refused. [docs/source.md](docs/source.md) states the source, its
  path rules and that guard for an implementation in any language,
  beside the parts of the specification they rest on.
- `Files`, `Open` and `Rules` reach a skill's resources and its parsed
  `allowed-tools`; enforcement is the host's. A token that opens a
  specifier and supplies none, `Bash()`, is refused rather than parsed
  as the bare `Bash`, which grants every call of the tool.
- `Encode` writes a skill back; `Parse(Encode(s))` yields `s`.

## Skills over MCP

A server of the MCP extension `io.modelcontextprotocol/skills` (beta) lists
its skills with their frontmatter and with the size and digest of every
file. A host makes a `Skill` of each entry and gives them to `Discover` as
one more source:

```go
var skills []*agentskill.Skill
for _, e := range entries { // from skills/list
	s, err := agentskill.FromEntry("docs", e, func(ctx context.Context, uri string) ([]byte, error) {
		return readResource(ctx, uri) // resources/read, on the same server
	})
	if err != nil {
		log.Print(err)
		continue
	}
	skills = append(skills, s)
}
catalog, err := agentskill.Discover(local, agentskill.Source{Location: "docs", Qualifier: "docs", Skills: skills})
```

`"docs"` is the host's name for the server, never the server's own.
Nothing is fetched until the model reads a skill, only the files the entry
lists can be, and what comes is held to the digest listed. That says the
server is consistent, not that it can be trusted. Its skills are text from
a server: each has the server's name in `Server`, its `Rules()` are none
whatever its `allowed-tools` asks for (`ParseRules` reads them for a host that
wants them), and its source belongs after the person's own, since the first to
claim a name has it.
A skill whose files a server makes as they are read, `"dynamic"`, cannot be
checked and is refused.

`agentskill/server` is a server of the extension over directories, a module
of its own. `server.New` returns one for any transport of the MCP Go SDK, and
the command serves over stdio:

```sh
cd server && go build ./cmd/agentskill-mcp   # not go install pkg@version: the module has a replace
agentskill-mcp -dir ~/.claude/skills -dir /srv/skills -manage ~/.learned
```

`-dir` is a directory of skills. `-manage` is one more, apart from those, in
which a model writes skills with the tool `skill_manage`. Any client of the
server may write there: the server asks nobody, and whether a model's call may
run is the host's to decide. The directories are read at each request, so
a skill is served as it is now. One that cannot be served, being over the
extension's limits say, is not listed: `skills/get` of it says why, and so does
a line on standard error (`Options.LeftOut`). The
server passes the
extension's own conformance scenarios; it does not offer
`resources/directory/read`, since every skill it lists is listed with all
its files.

## Conformance

The claim is bounded. Over the frontmatter both readers parse, and on
the rules of the specification, `Validate` gives `skills-ref` 0.1.1's
verdicts in its wording and `Prompt` is its `to-prompt` byte for byte.
Three classes of input fall outside that, and they part in different
directions.

- **The YAML dialect.** The reference parses frontmatter with
  `strictyaml`, which forbids flow style, anchors and aliases and
  infers no types. This module parses with `go.yaml.in/yaml/v3`, which
  allows them, so `metadata: {author: example-org}` loads here and is
  refused there. The one member of that class where the two readers
  disagreed about what a skill *says* rather than whether it loads, a
  repeated key, is refused on both sides.
- **Unicode normalisation.** The reference normalises the name and the
  directory name to NFKC before comparing them and before checking the
  character rules; this module compares them as written, so a name
  whose ligature folds to the directory name is valid there and
  rejected here. Closing it needs `golang.org/x/text`, which the
  module's dependency rule excludes.
- **An empty `allowed-tools` specifier.** `Bash()` and `Bash(!)` are
  refused here and accepted there, deliberately: an empty specifier is
  indistinguishable from the bare `Bash`, which grants every call of
  the tool.

`testdata/ref` holds the fixture tree with what `skills-ref` 0.1.1
printed over it; the tests compare both sides, so a divergence that is
not one of these fails the build. `make interop` runs the reference CLI
live over `testdata/skills`.

## CLI

`go run ./cmd/agentskill` mirrors the reference CLI: `validate`,
`read-properties` and `to-prompt`. `make interop` diffs its output
against `skills-ref` over the fixtures.

## Development

```sh
make check    # gofmt, tidy, vet, deps, replaces, staticcheck, govulncheck, race tests, both modules
make interop  # needs uvx and the network
```

Golden outputs live under `testdata/golden`; regenerate with `go test
. -update` and review the diff.

## License

MIT; see [LICENSE](LICENSE). [NOTICE](NOTICE) credits the Agent Skills
project, whose specification (CC BY 4.0) `docs/source.md` quotes and
whose reference library (Apache 2.0) `Validate` and `Prompt` match.
