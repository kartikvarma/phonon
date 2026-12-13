# Task: Deterministic TokenExporter and phonon tokens --format ids

- **id:** t20
- **slice:** tokens-bpe
- **status:** done

## Acceptance criteria

- [x] `internal/tokens` implements `TokenExporter.Export` emitting `[]uint32` BPE IDs and `TokenSpan` offsets within the requested `--tokens` budget.
- [x] Chunks are sorted deterministically by `(tier, chunkHash)` so repeated queries produce byte-identical prefix token arrays for KV-cache reuse.
- [x] `query.Request`, `daemon`, and `phonon tokens --format ids` render TOON and `--json` output, and return `invalid_query` for `--format vec` until `vector-store` lands.
- [x] `go test -race -tags notreesitter ./...` and `go build -tags notreesitter ./cmd/phonon` pass cleanly.
