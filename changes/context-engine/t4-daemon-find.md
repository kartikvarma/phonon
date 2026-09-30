# Task: Daemon, status, and find

- **id:** t4
- **slice:** find
- **status:** proposed

## Acceptance criteria

- [ ] One daemon serves one absolute root. The socket is `<root>/.context-engine/daemon.sock`, mode `0600`, with no TCP listener.
- [ ] `find` waits until the file list is published, up to 30 seconds, then returns `not_ready`.
- [ ] No-argument `context-engine` prints live status in TOON and spawns the daemon when the socket is absent.
- [ ] `context-engine find` prints TOON on stdout with `phase`, `message`, `partial`, and default columns `path`, `kind`, `line`.
- [ ] `--json` prints the socket object. An unknown flag exits 2 with `error: unknown_flag` on stdout. A `..` path returns `invalid_query` and does not read outside the root.
- [ ] Two concurrent finds during a swap pass the race detector.
- [ ] The phase set published here is the file-list portion. Search and symbol waits are implemented in their own slices.

## Interfaces this task owns

- `Daemon` — resident process, socket, single writer, watch debounce.
- `QueryFind` — fuzzy path query over the socket.
- `QueryStatus` — phase, message, and partial flag.

## Test plan

`go test ./...` and `go test -race` on the concurrent-find test.

Spec: [docs/design/06-query-api.md](../../docs/design/06-query-api.md) and the watch section of [docs/design/01-indexer.md](../../docs/design/01-indexer.md).

## Notes

Closing the client does not stop the daemon. There is no idle timeout in this slice.
