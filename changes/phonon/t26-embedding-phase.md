# Task: Non-blocking embedding phase

- **id:** t26
- **slice:** vector-store
- **status:** done

## Acceptance criteria

- [x] After symbols finish, the daemon loads `<root>/.phonon/snapshot/vectors.bin`, opens the configured backend, and embeds chunks in batches of 16. While it runs, `status.phase` is `embedding` and `status.message` is `Symbols ready. Embeddings {chunksEmbedded}/{chunksTotal}.`. `find`, `search`, `define`, `callers`, `map`, and `pack` do not wait for it.
- [x] A chunk whose `chunkHash` is already in the loaded `Set` is copied without calling the backend. Editing one function re-embeds only that function's chunks.
- [x] Watch events mark files dirty. Embedding for dirty files runs after 750 ms without a new event. Deleted files leave the `Set`.
- [x] When the configured model is not `none` and the backend cannot open, the phase is `ready` and the message ends with `Embeddings unavailable; using lexical and symbol index.`. While a prefetch lock is live, the message keeps `Downloading <model> (<pct>%).` instead. With no config, `none`, or `-tags noembed`, the message stays `Index ready.`.
- [x] `status --json` reports `filesEmbedded`, `chunksEmbedded`, and `embedMs`, each omitted when zero.
- [x] `vectors.bin` is saved after each embedding pass.

## Interfaces this task owns

- `Daemon` embedding pass and its `QueryStatus` fields.

## Contract

The daemon gains `openBackend func(embed.ModelSpec) (embed.Backend, error)`. `New` sets it to `embed.OpenBackend` with the cache directory and a `daemon.log` line writer. Tests replace it with `embed.NewFakeBackend`.

The store phase stays `ready`. The daemon reports `embedding` from its own state, so the existing waits on `symbols` and `ready` do not change.

## Test plan

`go test -tags notreesitter ./internal/daemon`

`go test -tags noembed ./...`

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Files

- Modify: `internal/daemon/daemon.go`, `internal/daemon/daemon_test.go`, `internal/store/store.go`, `internal/store/store_test.go`
- Use: `internal/vectors`, `internal/embed`, `internal/tokens`

## Notes

`OpenBackend` returns `session unavailable` on a real machine until `ort-session`, so only `FakeBackend` produces vectors in this slice.

Implemented on `vector-store`. `Daemon.embedPass` runs after `symbols` in batches of 16, reuses existing `chunkHash` entries from `vectors.bin`, coalesces watch dirty files over a 750 ms quiet window via `embedLoop`, reports `embedding` and telemetry in `statusResponse`, and degrades to `Embeddings unavailable; using lexical and symbol index.` when the backend fails. `Store.Save` was updated to rename `files.gob` and `manifest.gob` in place inside `snapshot/` so sibling `vectors.bin` is preserved across snapshot saves. Verified with `go test -count=1 -race -tags notreesitter ./internal/vectors ./internal/store ./internal/daemon`, `go test -race -tags notreesitter ./...`, and `go test -tags "noembed notreesitter" ./...` (full cgo tree-sitter builds on this macOS x86_64 host hit Go 1.26's `disallowed LTO section __LLVM,__bitcode` error in the prebuilt `tree-sitter-language-pack` archive).
