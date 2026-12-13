# Task: pack, semantic search, and pack_context

- **id:** t32
- **slice:** hybrid-pack
- **status:** done

## Acceptance criteria

- [x] `Pack` deletes the hand-tuned score loop and orders focal candidates with `Rank`. The vector list maps each `VectorHit` to `RankInput` in the order given. The lexical list is trigram hits that carry a `SymbolID`, in search order, then declaration symbols that `fuzzy.Match` the query and are not already listed, higher fuzzy score first. Neighbors stay 1-hop `calls` and `imports`. Peripheral files stay the remaining files by the same PageRank. `partial` stays true when the vector list is empty. `TestPackBudgetsAndDropOrder` and `TestPackPruneAndVectorPartial` still pass.
- [x] `Daemon.pack` embeds `ModelSpec.FormatQuery` through `openBackend` when `vecs` is non-empty and embeddings are available, calls `Search` with limit 128, converts each `Hit` to `VectorHit` (`SymbolID`, `FileID`, `float64(Score)`), and passes those hits to `Pack`. A `none` model, an empty set, `embedUnavailable`, or a backend error skips the embed and packs from lexical plus PageRank. An in-progress embedding pass still searches the vectors already stored and leaves `partial` true.
- [x] `phonon search --semantic` sets `Request.Semantic`. The daemon ranks symbols with `Rank` and returns them as hits (`path`, `line`, `kind`, `name`). Regex, case, word, and glob still apply to the lexical half. Without the flag, search stays the trigram search. Missing vectors or a live embedding pass set `partial` true and still return the lexical ranking.
- [x] MCP `pack_context` calls op `pack` and returns `query.FormatPack`. Its arguments are `query`, `budget`, `tokenizer`, `prune`, `focal`, `partial`, and `fields`. `skills/phonon/SKILL.md` names the tool.
- [x] `-tags noembed` builds. Pack and search keep working with no vector hits.

## Interfaces this task owns

- `Daemon.pack` vector lookup, `QuerySearch` semantic flag, and MCP `pack_context`.

## Files

- Modify: `internal/tokens/pack.go`, `internal/tokens/pack_test.go`
- Modify: `internal/daemon/daemon.go`, `internal/daemon/daemon_test.go`
- Modify: `internal/query/query.go`
- Modify: `internal/cli/cli.go`, `internal/cli/cli_test.go`
- Modify: `internal/mcp/mcp.go`, `internal/mcp/mcp_test.go`
- Modify: `skills/phonon/SKILL.md`

## Test plan

`go test -race -tags notreesitter ./internal/tokens ./internal/daemon ./internal/cli ./internal/mcp`

`go test -tags "noembed notreesitter" ./internal/tokens ./internal/daemon ./internal/cli ./internal/mcp`

Daemon tests inject `embed.NewFakeBackend`. One test shows a vector hit changing `pack` focal order. One test shows `search` with `Semantic` returning that symbol, and the same request without `Semantic` staying on the trigram hit. One MCP test lists `pack_context` and checks that its text matches `FormatPack`.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

Land this in two commits so each stays near six files. First commit: `pack`, `query.Request.Semantic`, and the daemon. Second commit: the CLI flag, MCP `pack_context`, and the skill. Do not add `tokens --format vec` here.

Implemented on `hybrid-pack`. `TestPackPrefersStrongerFusionOverPageRank` locks focal order. `TestDaemonPackAndSemanticUseVectors` uses `FakeBackend` and, under `-tags noembed`, checks the lexical fallback. MCP `pack_context` matches `FormatPack`. Verified with `go test -count=1 -tags notreesitter ./internal/tokens ./internal/daemon ./internal/cli ./internal/mcp` and `go test -count=1 -tags "noembed notreesitter" ./internal/tokens ./internal/daemon ./internal/cli ./internal/mcp`.
