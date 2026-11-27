# Task: ModelSpec registry and pooling

- **id:** t21
- **slice:** embed-runtime
- **status:** done

## Acceptance criteria

- [x] `internal/embed` exports `Lookup` for `gemma2` (default), `qwen3`, and `none` with the dims, prefixes, pooling, and quantization rules in `docs/design/07-embeddings.md`.
- [x] `gemma2` mean-pools with an attention mask, truncates `768` to the requested dims, L2-normalizes, and rejects `fp16`.
- [x] `qwen3` last-token pools, prefixes only queries, and `Allowed` is true only when an accelerator is present and RAM is at least 16 GB.
- [x] `none` does not pool.

## Interfaces this task owns

- `ModelSpec` — profile registry, query/document text, pooling, and the hardware gate.

## Test plan

`go test -tags notreesitter ./internal/embed`

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Files

- Create: `internal/embed/spec.go`, `internal/embed/spec_test.go`

## Notes

Implemented on `embed-runtime`. `go test -tags notreesitter ./internal/embed` covers `Lookup`, mean pool, last-token pool, the `fp16` rejection, and the qwen3 hardware gate. ONNX loading is t22. Setup and prefetch are t23. Chunking and `vectors.bin` belong to `vector-store`.
