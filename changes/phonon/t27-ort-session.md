# Task: OrtApi purego bindings and session lifecycle

- **id:** t27
- **slice:** ort-session
- **status:** proposed

## Acceptance criteria

- [ ] `loadORTAPI` dlopens `libonnxruntime.{dylib,so}` with `purego`, resolves `OrtGetApiBase`, calls `GetApi(17)`, and binds the required `OrtApi` function table slots (plus optional EP slots) with zero CGo or static `.a` linking.
- [ ] `OpenBackend` locates the model (`model_quantized.onnx` or `model.onnx`) and `tokenizer.json`, creates `OrtEnv` and `OrtMemoryInfo`, probes execution providers in `providersFor` order via `selectProvider`, falls back to CPU with one log line on accelerator failure, and inspects input/output tensor metadata.
- [ ] `DeviceInfo` reports the selected `Provider`, normalized `Accelerator` (`npu`, `gpu`, `cpu`), `ModelID`, `Dims`, and `MaxTokens`.
- [ ] `Close` is idempotent, releases C handles in reverse order (`session`, `memInfo`, `env`), and calls `purego.Dlclose`. Any failure in `OpenBackend` cleans up all allocated C handles and closes the library.
- [ ] `go test -tags noembed ./internal/embed` continues to build and pass without `ort_api.go`.

## Interfaces this task owns

- `loadORTAPI` and `ortAPI` in `internal/embed/ort_api.go`
- `OpenBackend` session initialization and `ortSessionBackend` lifecycle in `internal/embed/ort.go`

## Files

- Create: `internal/embed/ort_api.go` (`//go:build !noembed`)
- Modify: `internal/embed/ort.go` (`//go:build !noembed`)
- Create: `internal/embed/testdata/fake_ort.c`
- Modify: `internal/embed/ort_test.go` (`//go:build !noembed`)

## Test plan

- `go test -v -race -tags notreesitter ./internal/embed`
- `go test -tags noembed ./internal/embed`
- `go vet -tags notreesitter ./internal/embed`

Tests compile `testdata/fake_ort.c` into a temporary shared library with `cc -shared -fPIC` and verify `OpenBackend`, provider fallback logging, missing model files, and zero leaked C handles.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

`Embed` inference execution and tokenization are wired in t28.
