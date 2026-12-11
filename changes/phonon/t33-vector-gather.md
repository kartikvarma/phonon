# Task: Raw fp16 and int8 tensor gather from vectors.bin

- **id:** t33
- **slice:** latent-export
- **status:** proposed

## Acceptance criteria

- [ ] `vectors.Set.Dims() int` returns `0` when the receiver is nil and `s.dims` otherwise.
- [ ] `vectors.Set.Records() []Record` returns `nil` when empty or nil, and a fresh slice copy of every `Record` in the set otherwise.
- [ ] `vectors.Set.Gather(hashes [][32]byte, dtype string) (tensor []byte, scales []float32, err error)` validates `dtype` (`"fp16"` or `"int8"`), returns `nil, nil, nil` for empty `hashes`, guards against nil/empty sets, integer multiplication overflow, and missing chunk hashes, and preserves `runtime.KeepAlive(s)` while copying from `mmap`-backed slices.
- [ ] For `"fp16"`, `tensor` is contiguous row-major `2*N*D` little-endian bytes matching `Lookup`; for `"int8"`, `tensor` is `N*D` signed bytes and `scales` has length `N` matching `encode`. Both work before and after `Save` + `Load` (`unix.Mmap`).

## Interfaces this task owns

- `Set.Dims`, `Set.Records`, and `Set.Gather`.

## Files

- Modify: `internal/vectors/vectors.go`
- Modify: `internal/vectors/vectors_test.go`

## Test plan

`go test -count=1 -race -tags notreesitter ./internal/vectors`

Cover nil/empty sets, invalid `dtype`, missing chunk hash, `fp16` exact round-trip vs `Lookup`, and `int8` byte length + `scales` dequantization tolerance before and after `Save` + `Load`.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

`Gather` reads stored quantized bytes directly without re-encoding or invoking any embedding backend.
