# Task: Non-blocking embedding phase

- **id:** t26
- **slice:** vector-store
- **status:** pending

## Acceptance criteria

- [ ] After symbols finish, the daemon loads `<root>/.phonon/snapshot/vectors.bin`, opens the configured backend, and embeds chunks in batches of 16. While it runs, `status.phase` is `embedding` and `status.message` is `Symbols ready. Embeddings {chunksEmbedded}/{chunksTotal}.`. `find`, `search`, `define`, `callers`, `map`, and `pack` do not wait for it.
- [ ] A chunk whose `chunkHash` is already in the loaded `Set` is copied without calling the backend. Editing one function re-embeds only that function's chunks.
- [ ] Watch events mark files dirty. Embedding for dirty files runs after 750 ms without a new event. Deleted files leave the `Set`.
- [ ] When the configured model is not `none` and the backend cannot open, the phase is `ready` and the message ends with `Embeddings unavailable; using lexical and symbol index.`. While a prefetch lock is live, the message keeps `Downloading <model> (<pct>%).` instead. With no config, `none`, or `-tags noembed`, the message stays `Index ready.`.
- [ ] `status --json` reports `filesEmbedded`, `chunksEmbedded`, and `embedMs`, each omitted when zero.
- [ ] `vectors.bin` is saved after each embedding pass.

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

- Modify: `internal/daemon/daemon.go`, `internal/daemon/daemon_test.go`
- Use: `internal/vectors`, `internal/embed`, `internal/tokens`

## Notes

`OpenBackend` returns `session unavailable` on a real machine until `ort-session`, so only `FakeBackend` produces vectors in this slice.
