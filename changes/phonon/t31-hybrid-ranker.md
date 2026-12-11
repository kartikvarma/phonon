# Task: RRF fusion and PageRank seeds

- **id:** t31
- **slice:** hybrid-pack
- **status:** done

## Acceptance criteria

- [x] `tokens.Rank(view, vecHits, lexHits, query) []RankedSymbol` fuses the two lists with reciprocal rank fusion at `k = 60`. A symbol's score is the sum of `1/(60+rank)` for each list that contains it. Rank is the 1-based index of the symbol's first row in that list. Later duplicates in the same list do not add another term.
- [x] Files that own a fused symbol are seeded at weight 10. A non-file symbol whose `Name` equals a whole `strings.Fields` term of `query` also seeds its file at 10. Every other file stays at 1. File scores come from `symbols.RankFiles` (damping 0.85, 20 iterations, `calls` and `imports` only).
- [x] The result keeps every non-file symbol that has an RRF score or a whole-term name match, and a file symbol when a `SymbolID` 0 vector hit names its file. Order is match strength descending, then file PageRank descending, a declaration before a file symbol, path ascending, `StartLine` ascending, then `SymbolID` ascending. Match strength is the RRF score, or `1/61` when a non-file symbol has no RRF score and its name equals a whole query term. A nil view returns nil. Empty hit lists and no whole-term name match return nil.
- [x] `Rank` does not read `vectors.bin`, call a backend, or change `Pack`.

## Interfaces this task owns

- `tokens.RankInput`, `tokens.RankedSymbol`, and `tokens.Rank`.

## Files

- Create: `internal/tokens/rank.go`
- Create: `internal/tokens/rank_test.go`

## Test plan

`go test -tags notreesitter ./internal/tokens`

Lock `k = 60` with one symbol at vector rank 1 and lexical rank 2: its score is `1/61 + 1/62`. A symbol present in only one list gets one term. On the pack fixture, a single vector hit for `RecordMetric` and the query `unrelated semantic query` ranks `RecordMetric` first. The query `VerifyToken` with empty hit lists still returns `VerifyToken` first through the name seed.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

`Pack` switches to this order in t32. Until then the hand-tuned score in `pack.go` stays.

Implemented on `hybrid-pack`. `TestRank` locks `1/61 + 1/62`, ignores a duplicate row and a `file` symbol, and checks the pack fixture. `TestRankMatchStrengthAndStaleHits` locks strength-before-PageRank, unknown ids, and `SymbolID` 0 file windows. Verified with `go test -count=1 -tags notreesitter ./internal/tokens`.
