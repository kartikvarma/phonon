# Task: Native BPE tokenizer and exact map budgets

- **id:** t18
- **slice:** tokens-bpe
- **status:** done

## Acceptance criteria

- [x] `internal/tokens` exports `Tokenizer`, `Default()`, and `Open(spec)` supporting `o200k_base` (default), `cl100k_base`, and local HuggingFace `tokenizer.json` BPE files with zero network calls.
- [x] `Tokenizer.Encode` and `Decode` round-trip UTF-8 Go, Python, and TypeScript fixtures identically to `o200k_base` reference vectors and pass `-race`.
- [x] `symbols.RankFiles` and `symbols.MapSymbolsWith` measure exact token costs via the active `Tokenizer` instead of the 4-byte estimate.
- [x] `daemon.symbolMap`, `query.Request.Tokenizer`, and `phonon map --tokenizer` wire exact BPE token budgeting through the CLI and socket.
