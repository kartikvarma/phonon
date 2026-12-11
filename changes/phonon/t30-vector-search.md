# Task: vectors.bin coarse-to-fine search

- **id:** t30
- **slice:** hybrid-pack
- **status:** done

## Acceptance criteria

- [x] `vectors.Set.Search(query []float32, limit int) ([]Hit, error)` reads the stored sign sketch, int8 codes, and fp16 payload. It does not mutate the set or its mmap.
- [x] A nil set, an empty set, `limit < 1`, or an all-zero query returns `nil, nil`. A query whose length is not `dims` returns an error whose text is `vector width <got>, want <dims>`.
- [x] Coarse rank uses the same `encode` as indexing. For each row the int8 score is `queryScale * row.scale * Σ int8(query[i]) * int8(row[i])`. Ties break to the smaller Hamming distance between sign sketches, then `FileID`, `SymbolID`, and `Hash` ascending. The coarse pool is the top `min(n, max(128, limit))` rows.
- [x] Those rows are reranked by the dot product of the L2-normalized query and the fp16-decoded row. `Hit.Score` is that dot product. The result is the first `limit` rows, ordered by score descending, then `FileID`, `SymbolID`, and `Hash` ascending.
- [x] When the set has more than 128 rows, a row with a negative int8 score against the query is absent from a 128-hit result.

## Interfaces this task owns

- `vectors.Hit` and `Set.Search`.

## Files

- Modify: `internal/vectors/vectors.go`
- Modify: `internal/vectors/vectors_test.go`

## Test plan

`go test -tags notreesitter ./internal/vectors`

Build the set with `Swap` and known unit vectors. A query equal to one stored vector returns that record first with a score near 1. `limit` 1 returns one hit. Cover the width error, the zero query, and a set of more than 128 rows.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

`Search` does not embed the query and does not open ONNX Runtime. The caller passes the already pooled query vector.

Implemented on `hybrid-pack`. `TestSearch` covers the empty inputs, the width error, a 129-row pool that drops the worse Hamming tie, an int8/fp16 order disagreement, and an unchanged mmap. Verified with `go test -count=1 -tags notreesitter ./internal/vectors`.
