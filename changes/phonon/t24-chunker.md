# Task: AST chunker and chunk hashes

- **id:** t24
- **slice:** vector-store
- **status:** pending

## Acceptance criteria

- [ ] Every `func`, `method`, `class`, `struct`, or `interface` symbol with `SpanKnown` becomes one chunk over `[StartLine, EndLine]`. `SymbolID` is the symbol ID.
- [ ] A symbol whose formatted text counts more than `spec.MaxTokens` splits into line windows that each fit, and each window after the first starts on the earliest line that keeps at least 32 tokens of overlap. A single line longer than the cap is its own window.
- [ ] A file with no such symbol splits into 128-line windows with a 16-line overlap. `SymbolID` is `0`. An empty file has no chunks.
- [ ] `Text` is `spec.FormatDoc(path, name, code)`. `Hash` is `sha256(spec.ID + "\x00" + Text)`. The same input returns the same chunks in the same order.

## Interfaces this task owns

- `Chunker` — `vectors.Chunks`.

## Contract

```go
type Chunk struct {
    Hash      [32]byte
    FileID    uint32
    SymbolID  uint64
    StartLine int
    EndLine   int
    Tokens    int
    Text      string
}

func Chunks(spec embed.ModelSpec, fileID uint32, path string, src []byte, syms []store.Symbol, count func(string) int) []Chunk
```

`count` is the token counter. The daemon passes `tokens.Default().Count` until `ort-session` loads the model tokenizer.

## Test plan

`go test -tags notreesitter ./internal/vectors`

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Files

- Create: `internal/vectors/chunk.go`, `internal/vectors/chunk_test.go`
- Use: `internal/embed/spec.go` (`FormatDoc`, `MaxTokens`), `internal/store` (`Symbol`)

## Notes

Child AST block splitting is replaced by line windows because `store.Symbol` does not record child blocks.
