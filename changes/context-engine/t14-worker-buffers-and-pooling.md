# Task: Worker buffer reuse, zero-alloc fast reject, and CGo parser pooling

- **id:** t14
- **slice:** fast-index
- **status:** done

## Acceptance criteria

- [x] Search workers reuse per-goroutine `rawBuf` and `foldBuf` slices (capped at `maxLine`) via `index.ReadInto` and run whole-buffer `bytes.Index` fast reject before line splitting, allocating 0 bytes on false-positive trigram files (`TestConfirmBytesFastRejectZeroAllocs`).
- [x] `symbols.Resolve` builds `byPath` once per resolve pass and scans imported file symbols without per-edge slice allocations; `walkCalls` pre-indexes `calls` edges into an adjacency map.
- [x] `grammar/pack.go` caches `captureNames` on `langParser` and pools `*tree_sitter.Parser` and `*tree_sitter.QueryCursor` in bounded channels (`GOMAXPROCS(0)`), calling `parser.Reset()` on reuse and closing on panic.
