# context-engine

Local Go engine that indexes one worktree and answers path, content, and symbol queries for agents.

## Build and test

```sh
go test ./...
go build -o context-engine ./cmd/context-engine
```

Symbol extraction, in the symbols slice, loads tree-sitter parsers through cgo and downloads a parser into the user cache the first time a language appears. The find slice does not fetch parsers. Tests must not hit the network. The regex-only path is selected with `-tags notreesitter`:

```sh
go test -tags notreesitter ./...
```

The design lives in `docs/design.md` and `docs/design/`. The slice plan lives in `changes/context-engine/plan.md`.

## Branches

`main` is production. `dev` is the active development branch. Slice pull requests target `dev`. Do not merge into `main` unless the user asks. The remote is `origin`, `https://github.com/kartikvarma/context-engine.git`.

# Harness

This project uses AI Harness. Before a new feature, bug fix, or new repo:

1. Read `.agents/skills/using-superpowers/SKILL.md` (check skills before acting).
2. Read `.agents/skills/harness/SKILL.md` and follow it.

If those paths are missing, the pack is installed at `~/ai-harness`. Read the same files there. Do not vendor that repository into this one.
