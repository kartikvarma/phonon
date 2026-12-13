# Task: Pinned artifact digests and archive extraction

- **id:** t29
- **slice:** ort-session
- **status:** done

## Acceptance criteria

- [x] `ortVersion` is `1.23.2` and `internal/embed/artifacts.go` pins URLs and SHA-256 digests for ONNX Runtime native shared libraries (Maven Central `onnxruntime-1.23.2.jar` for `darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`), `gemma2` (`onnx-community/embeddinggemma-300m-ONNX` pinned commit), and `qwen3` (`onnx-community/Qwen3-Embedding-0.6B-ONNX` pinned commit).
- [x] `Pinned(model)` returns true for `gemma2` and `qwen3` on supported platforms, validating both `SHA256` and `ArchiveSHA256` when `ArchiveEntry != ""`.
- [x] `Prefetch` verifies `ArchiveSHA256` on the downloaded archive before opening it with `archive/zip`, extracts `ArchiveEntry` to a temp file, verifies the extracted file's `SHA256`, and atomically renames it into place.
- [x] `phonon setup` spawns `phonon prefetch` when `Pinned` is true and skips with `prefetch skipped: artifact digests are not pinned` when unpinned; CLI tests remain offline.

## Interfaces this task owns

- `Artifact`, `Artifacts`, `Pinned` in `internal/embed/artifacts.go`
- `Prefetch` archive verification and extraction in `internal/embed/setup.go`
- `prefetchArtifacts` hook in `internal/cli/cli.go`

## Files

- Modify: `internal/embed/artifacts.go`, `internal/embed/setup.go`, `internal/embed/setup_test.go`, `internal/cli/cli.go`, `internal/cli/cli_test.go`

## Test plan

- `go vet -tags notreesitter ./...`
- `go test -count=1 -race -tags notreesitter ./...`
- `go test -count=1 -tags "noembed notreesitter" ./...`
- `go build -tags notreesitter -o /tmp/phonon-test ./cmd/phonon && rm /tmp/phonon-test`

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

`embeddinggemma-300m-ONNX` references `model_quantized.onnx_data` as its external weights file, matching `modelFilePath` preference for `model_quantized.onnx`.

Implemented on `ort-session`. Verified with `go vet -tags notreesitter ./...`, `go build -tags notreesitter ./cmd/phonon`, `go test -count=1 -race -tags notreesitter ./...`, and `go test -count=1 -tags "noembed notreesitter" ./...` (all offline using `httptest` and fake ORT C library).
