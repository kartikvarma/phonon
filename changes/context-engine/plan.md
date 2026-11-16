# Plan: Context engine

- **id:** context-engine
- **pr_policy:** one_slice_one_pr
- **branches:** `main` is production. `dev` is active development. Each slice is one pull request into `dev`.
- **design:** [docs/design.md](../../docs/design.md)

The find, search, symbols, and mcp slices are merged into `dev`.

A slice is demonstrable from the CLI before the next slice exists. Commits inside a slice stay around five or six files. Tests are `go test ./...`. Tree-sitter tests that would download a grammar must use a fake downloader. `go test -tags notreesitter ./...` stays on the regex outline and does not open the network.

## Slices

| Order | Slice | Pull request | Demonstrates | Depends on |
|---|---|---|---|---|
| 1 | find | into `dev` | `context-engine find` and `status` | — |
| 2 | search | into `dev` | `context-engine search` | find |
| 3 | symbols | into `dev` | `define`, `callers`, `map` | find |
| 4 | mcp | into `dev` | the same operations over stdio, tool text in TOON | find, search, symbols |
| 5 | agent-install | into `dev` | install-time skill or per-worktree MCP | mcp |

Search does not wait on symbols. The `def` column in search results becomes meaningful in the symbols slice. The on-disk snapshot grows with each slice: file records, then trigram postings, then symbols and edges.

## find

Walk one worktree, ignore files, publish the file list, rank paths, and answer `find` and `status` in TOON. The daemon, socket, and phases through the published file list land here. Trigram postings and symbol extraction do not.

| Task | Owns | File |
|---|---|---|
| t1 | `Ignore`, `Index` file list | [t1-ignore-walk.md](t1-ignore-walk.md) |
| t2 | `Store` file records and the file snapshot | [t2-file-store.md](t2-file-store.md) |
| t3 | `Fuzzy` | [t3-fuzzy.md](t3-fuzzy.md) |
| t4 | `Daemon`, `QueryFind`, `QueryStatus` | [t4-daemon-find.md](t4-daemon-find.md) |

## search

Build trigrams after the file list, confirm hits, and answer `search` in TOON. `partial` on search follows the trigram pass.

| Task | Owns | File |
|---|---|---|
| t5 | `TrigramIndex` | [t5-trigrams.md](t5-trigrams.md) |
| t6 | `Searcher`, `QuerySearch` | [t6-search.md](t6-search.md) |

## symbols

Extract names after trigrams. Download a grammar on first use of a language into the user cache. Fall back to the regex outline when a grammar is missing. Answer `define`, `callers`, and `map`.

| Task | Owns | File |
|---|---|---|
| t7 | `Extractor` regex path, symbol records | [t7-regex-outline.md](t7-regex-outline.md) |
| t8 | `GrammarCache`, tree-sitter extraction | [t8-grammars.md](t8-grammars.md) |
| t9 | `Resolver`, `QueryDefine`, `QueryCallers`, `QueryMap` | [t9-define-callers-map.md](t9-define-callers-map.md) |

## mcp

Forward the six operations over MCP stdio. The tool-result text is the same TOON the CLI prints.

| Task | Owns | File |
|---|---|---|
| t10 | `MCPServer` | [t10-mcp.md](t10-mcp.md) |

## agent-install

Ask at install time whether agents should run the CLI through a skill or call the stdio server. The skill is the recommendation. MCP is registered for one worktree.

| Task | Owns | File |
|---|---|---|
| t11 | `AgentSkill`, `AgentMCP` | [t11-agent-install.md](t11-agent-install.md) |
