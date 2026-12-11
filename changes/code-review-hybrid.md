# Code review: hybrid-pack vs origin/dev

Review of branch `hybrid-pack` before a pull request into `dev`.
Merge-base: `869a41dabfeb2f708172d68b9789a2e014f7ba38` (`origin/dev`).
Working tree was clean at `f808c8c`. Line numbers refer to the post-change files at `f808c8c`.

Commits:

- `a15a338` docs: plan hybrid-pack slice (t30-t32)
- `6599890` vectors: coarse-to-fine search over vectors.bin
- `2e1721b` tokens: fuse vector and lexical ranks with RRF
- `e628778` daemon: rank pack and semantic search from vectors.bin
- `10d98b0` cli: add search --semantic
- `f808c8c` mcp: expose pack_context

19 files changed, 1045 insertions(+), 141 deletions(-).
Issue counts at first pass: 6 bugs, 3 suggestions, 2 nits.

Second pass reviewed the 16 unstaged modified files on top of `f808c8c` (line numbers on Issues 12–14 refer to the working tree at that point). Issues 1–11 are verified resolved.
Open now: none.

Fix every issue whose status is `open`. Update that issue's status to `resolved` when the change and a test that locks the behavior are in place. Leave the description and suggestion as written so the review record stays intact.

Verify with:

```sh
go vet -tags notreesitter ./...
go test -count=1 -race -tags notreesitter ./...
go test -count=1 -tags "noembed notreesitter" ./...
go build -tags notreesitter -o phonon ./cmd/phonon
```

## Summary

The `hybrid-pack` branch lands `vectors.Set.Search` (`t30`), RRF (`k = 60`) + PageRank fusion in `tokens.Rank` (`t31`), and wiring across `Pack`, `Daemon`, `phonon search --semantic`, and MCP `pack_context` (`t32`). `Set.Search`'s int8 coarse prefilter with Hamming tie-break and fp16 cosine rerank is clean, deterministic, and non-mutating on `mmap` data; `go vet -tags notreesitter ./...`, `go test -count=1 -tags "noembed notreesitter" ./...`, and all packages under `go test -count=1 -race -tags notreesitter ./...` pass (one timing-sensitive flake in `TestEmbeddingRestartByteIdenticalAndKeepsUnreadable` failed once under full-suite load and passed on re-run).

The major problems are runtime query latency and retrieval semantics: `Daemon.vectorHits` cold-loads and tears down the entire ONNX Runtime backend on every single query, `semanticSearch` leaks non-matching files past `--glob` and fails on multi-word fallback queries, `SymbolID == 0` line-window chunks are silently dropped while reporting `partial: false`, `FormatSearch` misdetects empty semantic results as trigram results, and the strict `PageRank`-before-`RRF` sort with a flat seed weight `10` allows weak rank-128 hits in central files to outrank exact rank-1 hits in leaf files.

Second pass: Issues 1–11 are resolved and locked by tests, and `go vet -tags notreesitter ./...`, `go test -count=1 -race -tags notreesitter ./...`, `go test -count=1 -tags "noembed notreesitter" ./...`, and `go build -tags notreesitter ./cmd/phonon` all pass. Remaining follow-ups are documented as Issues 12–14: `LexicalHits` still runs the case-insensitive subsequence fuzzy pass when `--case` or `--word` is set (Issue 12), switching config to `none` leaves the cached resident backend open (Issue 13), and `extractSymbolCode` on regex-outlined `file` symbols truncates before the first declaration (Issue 14). Note also that all 16 modified files are currently unstaged in the working tree and should be committed on `hybrid-pack` once these items are addressed.

## Issues

### Issue 1 -- Severity: bug
- File: internal/daemon/daemon.go:617
- Description: `vectorHits` calls `d.openBackend(spec)` and `defer backend.Close()` on every `pack` and `search --semantic` call (lines 617–621). With the real `ort-session` backend, each query `dlopen`s `libonnxruntime`, parses the 11–20 MB `tokenizer.json`, loads 309–613 MB of ONNX weights (plus CoreML/GPU compilation), embeds one query string, and tears the session down. Concurrent queries also load multiple copies of the model into memory simultaneously.
- Suggestion: Cache a resident `embed.Backend` on `Daemon` keyed by `(modelID, dims)` (and close it when config changes or on daemon shutdown; `ortSessionBackend.Embed` is already serialized with a mutex). Add a daemon test with a counting `openBackend` confirming multiple `pack` / `search --semantic` queries open the backend once.
- Status: resolved

### Issue 2 -- Severity: bug
- File: internal/daemon/daemon.go:522
- Description: `semanticSearch` passes `req.Glob` only to the lexical `search.Search` call (line 529). Vector hits from `d.vectorHits` and whole-term `Name` matches inside `tokens.Rank` are never filtered against `req.Glob`, so `phonon search "auth" --semantic --glob "*.go"` can return symbols from `.ts` or `.py` files. In addition, `semanticSearch` never sets `resp.Truncated` when `len(ranked) > limit` (lines 561–586) and never propagates `resp.Scanned` from `result.Scanned`.
- Suggestion: Filter `vecHits` (and/or filter `ranked` symbols by `req.Glob` using `search`'s glob matcher before truncating to `limit`), propagate `resp.Scanned = result.Scanned`, and set `resp.Truncated = len(ranked) > limit`. Add a test covering `--semantic --glob` excluding a vector/name hit in a non-matching path and checking `truncated`.
- Status: resolved

### Issue 3 -- Severity: bug
- File: internal/tokens/pack.go:124
- Description: `vectors.Chunks` creates 128-line window chunks with `SymbolID == 0` for files without `SpanKnown` symbols (including every regex-outlined file under `-tags notreesitter` and prose/config files). Both `Rank` (`internal/tokens/rank.go:38`) and `Pack` (`internal/tokens/pack.go:143`) skip every hit with `hit.SymbolID == 0`, and `semanticSearch` maps `SymbolID == 0` into `Rank` where it is likewise ignored. However, `Pack` computes `partial := len(vectors) == 0` at line 124 before dropping `SymbolID == 0` hits, so all vector hits can be discarded while `Pack` reports `partial: false`.
- Suggestion: Either use `FileID` from `SymbolID == 0` vector hits to seed `Rank` / surface matching file chunks, or compute `partial` from the count of usable vector hits (after filtering `SymbolID == 0`). Add a test locking the chosen behavior for `SymbolID == 0` vector hits.
- Status: resolved

### Issue 4 -- Severity: bug
- File: internal/tokens/rank.go:53
- Description: `d.vectorHits` returns up to 128 vector hits. `Rank` assigns the exact same flat seed weight `10` to every file appearing anywhere in `vecHits`, `lexHits`, or whole-term `Name` matches (lines 57–65), and then sorts results strictly by `PageRank` descending before `RRF` (lines 91–98). In any multi-file repository, a heavily imported utility file with a weak rank-128 vector hit has higher PageRank than a leaf file containing a rank-1 vector + rank-1 lexical + exact name match, and therefore outranks it (`RRF` only breaks exact floating-point PageRank ties). Note that `t31` specified this PageRank-first order, so resolving this requires updating the `t31`/`t32` ranking contract as well.
- Suggestion: Weight PageRank seeds proportionally to RRF / match strength (instead of flat `10` for all 128 hits) and/or combine normalized RRF + PageRank (or sort RRF-first / weighted-sum) so strong focal matches are not buried beneath central utility files. Update `t31-hybrid-ranker.md`, `rank_test.go`, and `TestPackPrefersPageRankOverVectorScore` accordingly.
- Status: resolved

### Issue 5 -- Severity: bug
- File: internal/daemon/daemon.go:524
- Description: Unlike `Pack`'s `lexicalHits` (`internal/tokens/pack.go:666-729`), which extracts `longestSearchTerm` for multi-word queries and falls back to `fuzzy.Match` over declaration symbol names, `semanticSearch` passes the raw multi-word `req.Query` straight to literal `search.Search` (lines 524–533) and never runs `fuzzy.Match`. When embeddings are unavailable (`-tags noembed`, `none`, or before embedding finishes), a multi-word query like `"verify token"` yields zero literal trigram hits and zero exact case-sensitive `terms[sym.Name]` hits in `Rank`, returning 0 results even when `VerifyToken` exists.
- Suggestion: Reuse `tokens`' lexical candidate builder (longest-term trigram hits + `fuzzy.Match` fallback, respecting `req.Glob`, `req.Regex`, `req.Case`, `req.Word`) in `semanticSearch` so multi-word queries degrade gracefully when vectors are absent. Add a daemon test with `-tags noembed` or `none` querying a multi-word phrase against `VerifyToken`.
- Status: resolved

### Issue 6 -- Severity: bug
- File: internal/query/query.go:322
- Description: `FormatSearch` detects semantic responses via `semanticShape(resp)` checking `hit.Name != ""` (lines 323–325, 376–383). When `phonon search "missing" --semantic` returns 0 hits, `semanticShape` returns false and `FormatSearch` renders the trigram formatter (emitting `Run 'phonon search <query> --glob <pattern>'` instead of `--semantic`). Additionally, `formatSemantic` ignores `fields` and `full` (lines 385–399), so `--fields symbol` does not display `Hit.Symbol` even though `daemon.semanticSearch` populates it.
- Suggestion: Record whether a search response is semantic explicitly (e.g., `Semantic bool` on `query.Response` or passing `semantic` to `FormatSearch` from the CLI/MCP), and support optional columns like `symbol` via `--fields` / `--full` in `formatSemantic`. Add tests in `query_test.go` / `cli_test.go` for 0-hit `--semantic` output and `--fields`.
- Status: resolved

### Issue 7 -- Severity: suggestion
- File: internal/mcp/mcp.go:179
- Description: `t32` wired `pack_context`, but `search_text` in `mcp.go` does not expose `semantic`: `toolArgs` (lines 194–214), the forwarded `query.Request` (lines 179–184), and `toolList()`'s `schema` (lines 291–302) all omit `semantic`, so MCP clients cannot invoke semantic search.
- Suggestion: Add `Semantic bool \`json:"semantic"\`` to `toolArgs`, forward `Semantic: args.Semantic` in `callTool`, and add `"semantic": prop("boolean")` to `toolList()`. Add an MCP test invoking `search_text` with `semantic: true` (and `FormatSearch` matching CLI output).
- Status: resolved

### Issue 8 -- Severity: suggestion
- File: internal/tokens/pack.go:148
- Description: `Pack` calls `Rank(view, vecHits, lexHits, queryStr)` (which runs `symbols.RankFiles(view, seeds)` for 20 PageRank iterations) and then immediately rebuilds the identical `seeds` map (`seeds[row.FileID] = 10`) and calls `symbols.RankFiles(view, seeds)` a second time at lines 149–153.
- Suggestion: Return `fileRank` alongside `ranked` from an internal helper (e.g., `rankWithFiles`) so `Pack` reuses the PageRank map computed during `Rank` without running 20 PageRank iterations twice per query.
- Status: resolved

### Issue 9 -- Severity: suggestion
- File: internal/vectors/vectors.go:154
- Description: In `Set.Search`, `max(peak, float32(math.Abs(float64(f))))` propagates `NaN` (and `+Inf` gives `scale = +Inf`, producing `NaN` in `f / scale`), bypassing the `peak == 0` guard and yielding `NaN` scores that violate strict weak ordering in `slices.SortFunc`. Also, `Set.Search` and `Set.Lookup` read slices backed by `s.m` (which unmaps via `runtime.SetFinalizer` on `s.m`) without `runtime.KeepAlive(s)`.
- Suggestion: Reject queries containing `math.IsNaN` or `math.IsInf` at the start of `Set.Search` with a descriptive error, and add `runtime.KeepAlive(s)` at the end of `Set.Search` and `Set.Lookup`. Add a test covering `NaN`/`Inf` queries in `vectors_test.go`.
- Status: resolved

### Issue 10 -- Severity: nit
- File: internal/tokens/rank.go:34
- Description: During the 750 ms embedding debounce window after an edit, `vectors.bin` may temporarily hold stale `SymbolID`s that are no longer in `view.Symbols`. In `Rank`, `add(vecHits)` increments `rank` for those stale IDs before the `byID[id]` check at line 62 filters them out, slightly lowering `1/(60+rank)` for valid symbols behind them.
- Suggestion: Skip hits in `add(vecHits)` (and `add(lexHits)`) whose `SymbolID` is absent from `byID` or has `Kind == "file"` before incrementing `rank`. Add a unit test in `rank_test.go` with an unknown `SymbolID` at rank 1.
- Status: resolved

### Issue 11 -- Severity: nit
- File: internal/daemon/daemon.go:1470
- Description: `exportTokens` still passes `nil` vectors to `TokenExporter.Export` instead of `d.vectorHits`.
- Suggestion: Intentional to keep `tokens --format vec` / `latent-export` scoped cleanly; either wire `d.vectorHits` into `exportTokens` now or leave it explicitly for `latent-export`.
- Status: resolved

### Issue 12 -- Severity: bug
- File: internal/tokens/pack.go:732
- Description: `LexicalHits` skips the `fuzzy.Match` fallback pass when `opt.Regex` is true (line 732), but still runs case-insensitive subsequence `fuzzy.Match` when `opt.CaseSensitive` or `opt.Word` is true. As a result, `phonon search "alpha" --semantic --case` or `--word` can still return `Alpha` or `AlphaBeta` via the fuzzy fallback, violating `t32`'s guarantee that regex, case, and word flags apply to the lexical half.
- Suggestion: Skip the fuzzy pass when `opt.Regex || opt.CaseSensitive || opt.Word` (or enforce exact case/word matching on fuzzy candidates), and add a test locking `--semantic --case` and `--semantic --word`.
- Status: resolved

### Issue 13 -- Severity: suggestion
- File: internal/daemon/daemon.go:608
- Description: When `config.json` is changed to `"model": "none"` (or removed) while the daemon is running, `vectorHits` (lines 608–614) and `embedPass` (lines 1817–1829) return early without calling `d.closeBackend()`, leaving the previously cached 300–600 MB model backend resident in memory until daemon shutdown.
- Suggestion: Call `d.closeBackend()` on the missing-config / `"none"` early-return paths in `vectorHits` and `embedPass`, and add a daemon test verifying the cached backend is closed when config switches to `none`.
- Status: resolved

### Issue 14 -- Severity: nit
- File: internal/tokens/pack.go:563
- Description: When a `SymbolID == 0` vector hit resolves to a `file` symbol with `SpanKnown == false` (regex-outline mode under `-tags notreesitter`), `extractSymbolCode` (lines 569–575) truncates `end` at `other.StartLine - 1` (the line before the first declaration), returning only the file header (`package ...`) instead of a file window.
- Suggestion: Skip the `other.StartLine` truncation loop in `extractSymbolCode` when `sym.Kind == "file"` (letting `end` fall back to `min(len(lines), start+maxFallbackLines-1)`), and add a unit test in `pack_test.go`.
- Status: resolved
