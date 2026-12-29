# Contributing

Issues and pull requests are welcome.

## Before you start

This library reads, validates and renders skills; it does not decide
where skills live, fetch anything, run scripts or enforce
`allowed-tools`. A skill on a server is fetched by the function the host
gives `FromEntry`. The nested module `server` is the MCP server; a change
that needs a transport belongs there, and one that needs a permission model
or the agent loop in the product or in a sibling module, and
the AGENTS.md convention is the sibling `agentsmd`.
`docs/plans/skill-layer.md` is the design; read it first.

For anything larger than a bug fix, open an issue first so the shape of
the change can be discussed before you spend time on it.

## Development

Go 1.26 or later is required. The full local check is:

```sh
make check        # gofmt, tidy, vet, deps, replaces, staticcheck, govulncheck, race tests
```

The root module depends on `openresponses`, `agenttool`, `go.yaml.in/yaml/v3`
and the standard library; `make deps` fails if anything else creeps
in. `agentturn` is a test dependency of the tool's integration test
and nothing more; a test enforces both rules. `go test ./...` at the root
does not cover `server`, a module of its own; the Makefile targets do.

Interoperability with the reference implementation is checked by
running the `skills-ref` CLI over the fixtures:

```sh
make interop      # needs uvx and the network
```

Fixtures live under `testdata/skills` with golden outputs under
`testdata/golden`; regenerate them with `go test . -update` and review
the diff. A fixture used by the
interop diff must produce the same output from both CLIs; a case where
this module differs by design is listed in `TestInterop`.

## Releases

The root module and the nested module `server` are released at one
version, from one commit, tagged `vX.Y.Z` and `server/vX.Y.Z`. With the
changelog's *Unreleased* section written:

```sh
make release VERSION=v0.1.0
```

points `server/go.mod` at the version, dates the changelog, runs `make tidy` and `make check`, commits, guards
and tags both with the changelog section as the message, and pushes the
branch and the tags in one atomic push. The release workflow publishes a
GitHub release per tag, and the Go module proxy picks the versions up. Before v1.0.0 the API may change between
minor versions; the changelog records every break.

`make release-guard TAG=<tag>` is what stands between a mistake and a
permanent one, and `make release` runs it for every tag it writes. It
refuses a dirty tree, a tag that already exists locally or on origin, a
version that sorts below the current root release or does not move its
module forward, a nested module that does not require the root at that
version, a root tag that is not this commit, and a module that will not
build with `GOWORK=off`. The root is guarded and tagged first, because a
nested module's guard needs the root tag to exist. Nothing is public until
the push, so a refusal costs a `git reset --hard HEAD~1` and a `git tag -d`.

`make replaces`, part of `check`, refuses a nested module that requires the
root without replacing it with the tree. There is no `go.work` here, so the
replace is the only thing building the tree against itself: without it the
next release would look for a version that does not exist yet.

## Pull requests

- Keep the change focused; unrelated cleanups belong in their own PR.
- Add or update tests. Tests are table-driven and run offline.
- Run `make check` before pushing. CI runs the same steps on the minimum
  and current Go versions.
- Note user-visible changes under *Unreleased* in `CHANGELOG.md`.
