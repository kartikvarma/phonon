# Task: ONNX Runtime backend

- **id:** t22
- **slice:** embed-runtime
- **status:** done

## Acceptance criteria

- [x] `Backend` loads ONNX Runtime with `purego` from `os.UserCacheDir()/phonon/runtime/<ort-version>/` and does not link a static `.a` or require cgo.
- [x] Session creation tries providers in the design order and falls back to CPU. One failure line is written to the caller-supplied log, not a second process.
- [x] `Embed` runs the active `ModelSpec`: query prefix or document text, pool, truncate to `DefaultDims`, L2-normalize. `gemma2` still rejects `fp16` weights before a session is created.
- [x] `FakeBackend` returns deterministic unit vectors from the input text and does not open a library or the network.
- [x] `go test -tags noembed ./internal/embed` builds. `OpenBackend` returns an error. `FakeBackend` still works.

## Interfaces this task owns

- `DeviceInfo` — `Provider`, `Accelerator`, `ModelID`, `Dims`, `MaxTokens`.
- `Backend` — `Info() DeviceInfo`, `Embed(ctx, inputs []string) ([][]float32, error)`, `Close() error`.

## Files

- Create: `internal/embed/backend.go`, `internal/embed/backend_test.go`, `internal/embed/ort.go`, `internal/embed/ort_off.go`
- Use: `internal/embed/spec.go` (`Lookup`, `Pool`, `FormatQuery`, `FormatDoc`, `CheckQuantization`)
- Use: `internal/tokens` to encode with the model `tokenizer.json` once prefetch has placed it. Until that file exists, `Embed` returns an error that names the missing file. `FakeBackend` does not read it.

## Contract

```go
type DeviceInfo struct {
    Provider    string
    Accelerator string
    ModelID     string
    Dims        int
    MaxTokens   int
}

type Backend interface {
    Info() DeviceInfo
    Embed(ctx context.Context, inputs []string) ([][]float32, error)
    Close() error
}

func OpenBackend(spec ModelSpec, cacheDir string, log func(string)) (Backend, error)
func NewFakeBackend(spec ModelSpec) (Backend, error)
```

Provider order, first session that loads wins:

- macOS arm64: CoreML, then CPU
- macOS amd64: CPU
- Linux: CUDA, then ROCm, then OpenVINO, then CPU
- Anything else: CPU

`log` receives one line when an accelerator provider fails and the CPU provider is used. A nil `log` drops the line.

`FakeBackend.Embed` hashes each input with SHA-256, fills `DefaultDims` floats from those bytes, and L2-normalizes. The same input returns the same vector. `none` makes `OpenBackend` and `NewFakeBackend` return an error.

`ort_off.go` is the whole `noembed` implementation of `OpenBackend`: return `fmt.Errorf("embeddings disabled")`.

## Test plan

`go test -tags notreesitter ./internal/embed`

`go test -tags noembed ./internal/embed`

Tests use `NewFakeBackend` and a stub library path. They do not download ONNX Runtime.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

Windows providers stay out of this slice. The embedding indexer phase stays in `vector-store`.

Implemented on `embed-runtime`. `OpenBackend` dlopens `runtime/1.27.0/libonnxruntime.{dylib,so}` with `purego` and does not run a graph. A missing library or `none` fails before `Dlopen`. `gemma2` `fp16` fails in `CheckQuantization` before the library is opened. Provider fallback is `selectProvider`. `NewFakeBackend` returns `(Backend, error)` so `none` can fail. `go test -tags notreesitter ./internal/embed` and `go test -tags noembed ./internal/embed` pass. Setup and prefetch stay in t23.
