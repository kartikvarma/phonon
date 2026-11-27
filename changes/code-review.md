# Code review: tokens-bpe vs origin/dev

Review of branch `tokens-bpe` before a pull request into `dev`.
Merge-base: `6d1e2f67c9e03f88b293bf96f7be7fb6c8afb11d`.
Working tree was clean. Line numbers are the post-change files on this branch.

Commits:

- `1a84331` Add v2 embeddings and token layer design docs and update plan
- `7d61bf6` t18: add native BPE tokenizer and exact map token budgets
- `ab4066b` t19: add 3-tier AST-pruned Packer and phonon pack CLI
- `1f93859` t20: add deterministic TokenExporter and phonon tokens --format ids
- `be83721` Address code review issues 1-9 for tokens-bpe

First pass: 26 files, 3248 insertions, 55 deletions. 5 bugs, 3 suggestions, 1 nit. All nine are resolved.
Second pass (`be83721` included): 29 files, 4430 insertions, 70 deletions. 0 new bugs in the nine fixes. One residual bug is open.

Address only issues whose status is `open`. Leave `resolved` issues as they are. When an open issue is fixed and a test locks the behavior, set its status to `resolved`. Do not rewrite the description or suggestion.

Verify with:

```sh
go test -race -tags notreesitter ./...
go build -tags notreesitter -o phonon ./cmd/phonon
```

## Summary

The branch adds a real offline `o200k_base` / `cl100k_base` tokenizer (tiktoken vocab is compiled in), wires it into `phonon map`, and lands a 3-tier packer plus `phonon pack` / `phonon tokens --format ids`. Builtin encode/decode round-trips and the budget ceiling on the packer's own counters look sound. The risky parts are the HuggingFace loader, which will silently emit the wrong IDs for a real `tokenizer.json`, and the export/ranking path, which does not actually guarantee the KV-cache prefix stability the slice claims. Pack TOON quoting and daemon-side tokenizer paths are the other user-visible gaps.

## Issues

### Issue 1 -- Severity: bug
- File: internal/tokens/hf_bpe.go:263
- Description: `Open(path)` accepts a HuggingFace BPE `tokenizer.json` but `encodeSegment` does not implement that file's tokenizer. `splitPreTokens` (line 382) ignores `pre_tokenizer` regex / `Metaspace` / normalizer and only approximates the GPT-2 split: contractions such as `don't` become `don` + `'` + `t` instead of `don` + `'t`, and a double space (`"a  b"`) is `["a", " ", " b"]` instead of `["a", "  ", "b"]`. `bpe` (line 298) then merges every non-overlapping occurrence of the best pair in one pass. HuggingFace tokenizers merge a single occurrence and recompute, so `["a","b","a","b"]` with ranks `(a,b)=1` and `(ab,a)=0` becomes `["ab","ab"]` here and `["aba","b"]` in HF. Pieces missing from the vocab are walked as raw UTF-8 bytes looking for `<0xHH>` (line 281) and otherwise dropped, so a byte-level rune such as `Ġ` (U+0120) is not mapped back to the original byte and characters can disappear. `phonon tokens --tokenizer model/tokenizer.json` will therefore feed a local model IDs that are not its vocabulary, with no error. The tests only round-trip a toy vocab where every merge is already in vocab and the text has no contraction or repeated space.
- Suggestion: Drive pre-tokenization from the JSON (ByteLevel pattern, Metaspace, normalizer) and merge one pair occurrence at a time, matching the `tokenizers` BPE model. On an unknown symbol, fall back to the pre-merge pieces or `unk`; do not skip bytes. Add a fixture taken from a real ByteLevel `tokenizer.json` (contraction, repeated whitespace, multibyte) and compare IDs to a known-good encode.
- Status: resolved

### Issue 2 -- Severity: bug
- File: internal/tokens/export.go:165
- Description: After `Pack` has already fit raw bodies into the budget, `Export` re-encodes a larger string (`// path:lines\n` + body, lines 105–129) and then walks chunks in `(tier, chunkHash)` order. The first chunk whose wrapped encoding exceeds the budget is sliced to the entire budget; every later chunk that does not fit is `continue`d past, not dropped. That inverts pack priority. With `--focal 100`, budget 30, and two tier-1 bodies of 10 and 12 tokens, both fit in `Pack`, but a ~20-token path header makes the wrapped forms 30 and 32. If the 12-token symbol hashes first, it is truncated to all 30 IDs and the higher-ranked symbol is omitted. The same `continue` can skip a tier-2 signature and still emit a later tier-3 summary. `TokensUsed` stays `<= budget`, but the ID sequence is not "tier 3, then tier 2, then truncate tier 1", and it is not the pack the query ranked.
- Suggestion: Charge the exact framed text inside `Pack`, or drop from the end of the sorted list (tier 3, then tier 2, then extra tier 1) until the framed encodings fit, and only then truncate the last remaining tier-1 chunk. Do not fill the whole budget by truncating whichever hash sorts first.
- Status: resolved

### Issue 3 -- Severity: bug
- File: internal/symbols/symbols.go:922
- Description: `phonon tokens` is specified to emit byte-identical ID prefixes for an unchanged snapshot. `Export` only sorts a set chosen by `Pack`, and `Pack` scores files with `symbols.RankFiles` (`pack.go:194`). `pageRank` accumulates `out` weights, the dangling mass, and incoming edge contributions by ranging over maps (lines 914, 925, 931, 937). Each `range` starts at a random bucket, so those float64 sums are not a pure function of the snapshot. Files that should tie, or that sit close after 20 iterations, can swap order; near a budget cutoff that changes which neighbor or peripheral chunk is kept, so the ID array changes across identical queries. `TestExportKVCacheDeterminismAndSpans` only reverses `snap.Symbols` and never re-runs under map-iteration jitter, and name-match bonuses on that fixture hide rank noise.
- Suggestion: Accumulate PageRank in sorted node-id order (and sort edge keys before adding into `next`). Add a test that calls `Export` many times on one snapshot with a tight budget and more than one similarly ranked file, and require identical `IDs`.
- Status: resolved

### Issue 4 -- Severity: bug
- File: internal/daemon/daemon.go:1075
- Description: `map`, `pack`, and `tokens` forward `--tokenizer` unchanged (`cli.go:352`, `cli.go:404`, `cli.go:458`) and the daemon calls `tokens.Open`, which `os.Stat`s a non-builtin spec against the daemon process cwd. The daemon is started once with `Setsid` and no `Dir` (`query.go:248`), so its cwd is whatever directory first launched it, not the client's cwd and not `--root`. A later `phonon pack --tokenizer ./tokenizer.json` from another directory fails with `unknown tokenizer` or, worse, loads a different file that happens to sit at that relative path in the old cwd. Builtin names `o200k_base` and `cl100k_base` are unaffected.
- Suggestion: In the CLI, `filepath.Abs` any spec that is not a builtin name before putting it on the request. Reject a path that escapes an intended root if you do not want the daemon to open arbitrary files the user names.
- Status: resolved

### Issue 5 -- Severity: bug
- File: internal/query/query.go:559
- Description: Focal `code` is quoted only when it contains `,`, `"`, newline, CR, or tab. TOON also requires quotes for `{`, `}`, `[`, `]`, `:`, `\`, `#`, and leading or trailing space. A one-line body or signature fallback such as `func HelperOne() int { return 1 }` or `[]int` is written raw into a comma row, which a TOON decoder will not read back as one field. Multiline bodies go through `strconv.Quote`, whose `\n`, `\t`, `\"`, and `\\` match the spec, but `\a`, `\b`, `\f`, `\v`, and `\xHH` (other controls, DEL, invalid UTF-8) are illegal TOON escapes and will be rejected. Neighbor `sig` cells go through `escapeCell` (line 551), which has the same hole for `{` and encodes an embedded quote as CSV `""` rather than `\"`. Real declaration lines include the `{`, even though the pack fixture's `Sig` strings omit it, so tests do not catch this.
- Suggestion: One quoting helper that implements the TOON string rules (`\"`, `\\`, `\n`, `\r`, `\t`, `\uXXXX` only for other C0 controls) and use it for `code`, `sig`, and symbol names. Cover a one-line function, a `[]T` signature, and a quote inside a body.
- Status: resolved

### Issue 6 -- Severity: suggestion
- File: internal/tokens/pack.go:304
- Description: `TokensUsed` sums `Tokenizer.Count` of the raw focal body, the neighbor signature, and `path:sym;sym`. `FormatPack` then adds the TOON header, column wrappers, and (once quoted) escaped newlines and quotes. `tokens: N/budget` can therefore sit under the cap while the text an agent actually sends is over `--tokens`. Export has the same gap in the other direction: the packer never sees the `// path` frame that `Export` encodes, which is what forces the second budget pass in Issue 2.
- Suggestion: Count the bytes you emit (framed export text, or the rendered focal/neighbor/peripheral rows) and drop tiers against that count. Keep the per-chunk counts as metadata, not as the budget.
- Status: resolved

### Issue 7 -- Severity: suggestion
- File: internal/tokens/pack.go:648
- Description: Pack `ChunkHash` is `sha256(path, kind, name, body)`. Export span `ChunkHash` is `sha256(tier, path, framedText)` (`export.go:195`), and a peripheral span's `SymbolID` is `fileID<<32`, i.e. the file container symbol, not a symbol in that file. The same chunk does not have one content address across `phonon pack` and `phonon tokens`, and a later `vectors.bin` lookup keyed the way `docs/design/07-embeddings.md` describes (`modelID` + formatted text) will match neither.
- Suggestion: Hash one canonical chunk payload in both paths, and leave `SymbolID` zero (or omit it) when the row is a file summary rather than a symbol.
- Status: resolved

### Issue 8 -- Severity: suggestion
- File: internal/tokens/pack.go:482
- Description: The comments at lines 353, 442, and 482 restate the tier-2 walk, the tier-3 walk, and the final drop loop. They do not say anything the following code does not already say.
- Suggestion: Delete them. Keep the preprocessor/shebang comment in `isCommentOnly`; that one records a non-obvious exception.
- Status: resolved

### Issue 9 -- Severity: nit
- File: go.mod:15
- Description: `github.com/tiktoken-go/tokenizer` is imported by `internal/tokens/tokenizer.go` but marked `// indirect`. `regexp2` is a true indirect dependency of that module. `go mod tidy` will rewrite this block.
- Suggestion: Run `go mod tidy` so the direct tokenizer requirement sits in the first `require` block.
- Status: resolved

## Second pass

Issues 1–9 are resolved in `be83721`. `go test -tags notreesitter` passed for `internal/tokens`, `internal/query`, `internal/symbols`, `internal/cli`, and `internal/daemon`. ByteLevel, Metaspace, and Replace/Lowercase fixtures match the first review. The only remaining defect is below.

### Issue 10 -- Severity: bug
- File: internal/tokens/hf_bpe.go:288
- Description: `compileNormalizer` returns a no-op for `NFC`, `NFKC`, `NFD`, and `NFKD` (line 288) and for any other unrecognized normalizer type (line 356). `compilePreTokenizer` does the same for an unrecognized pre-tokenizer type (line 492): it returns a nil step and no error, so that step is dropped. A `tokenizer.json` that uses Unicode normalization, or a pre-tokenizer this loader does not implement, still loads and then emits IDs that are not that model's vocabulary. ByteLevel, Metaspace, Whitespace, WhitespaceSplit, Split, Lowercase, Prepend, Strip, and Replace are implemented.
- Suggestion: Apply NFC/NFKC/NFD/NFKD with `golang.org/x/text/unicode/norm` inside `compileNormalizer`. Return an error from `compileNormalizer` and `compilePreTokenizer` for a type this loader does not implement, and fail `Open` on that error instead of skipping the step. Add a fixture whose normalizer is NFC (composed vs decomposed, for example `é` vs `e` + combining acute) and one whose pre-tokenizer type is unknown, and require `Open` to fail on the unknown type.
- Status: resolved
