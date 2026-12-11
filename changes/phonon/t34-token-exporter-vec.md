# Task: TokenExporter --format vec selection and tensor assembly

- **id:** t34
- **slice:** latent-export
- **status:** done

## Acceptance criteria

- [x] `ExportOpts` adds `Vectors VectorSource` (with `VecChunk` + `VectorSource` interface to avoid a `tokens -> vectors -> embed -> tokens` cycle) and `Model string`. `TokensResult` adds `Model`, `DType`, `Shape`, `Tensor`, `Scales`, and `TensorPath`.
- [x] `TokenExporter.Export` supports `Format == "vec"` with `DType` defaulting to `"fp16"` and accepting `"fp16"` or `"int8"` (rejecting any other format or dtype). `--format ids` behavior is unchanged.
- [x] When `view`, `Vectors`, or `queryStr` is empty, `Export` returns an empty success (`Shape: [0, dims]`, non-nil empty `Spans`, `Partial: true` when vectors or vector hits are missing).
- [x] Non-empty `--format vec` ranks symbols via `LexicalHits` + `rankWithFiles` across 3 tiers (1 vector = 1 soft token, capped by `Budget` default 2048 / max 32768 and `FocalPct` default 60% / 30% Tier 2 / remaining Tier 3), falls back to `SymbolID == 0` file-window chunks when `SpanKnown` declarations are absent (e.g. `-tags notreesitter`), deduplicates by `VecChunk.Hash`, and sorts surviving chunks deterministically by `(tier, chunkHash, path, startLine, symbolID)`.
- [x] `TokensResult` returns `[N, D]` `Shape`, contiguous `Tensor` + `Scales` from `Vectors.Gather`, and `Spans` with `StartToken = i`, `EndToken = i+1`, and hex `ChunkHash`.

## Interfaces this task owns

- `VecChunk`, `VectorSource`, `ExportOpts`, `TokensResult`, and `TokenExporter.Export` (`--format vec`).

## Files

- Modify: `internal/tokens/export.go`
- Modify: `internal/tokens/export_test.go`

## Test plan

`go test -count=1 -race -tags notreesitter ./internal/tokens`

Cover nil `Vectors` empty success, invalid `Format`/`DType`, `fp16` and `int8` shapes/scales/spans, tight budget truncation, snapshot-order determinism, and `SymbolID == 0` file-window fallback.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

`TokenExporter` never opens ONNX Runtime or writes temp files; it returns the assembled `[N, D]` bytes in `TokensResult.Tensor`.
