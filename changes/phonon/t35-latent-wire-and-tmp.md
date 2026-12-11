# Task: Wire schema, TOON format, tmp mmap spillover, and CLI tests

- **id:** t35
- **slice:** latent-export
- **status:** proposed

## Acceptance criteria

- [ ] `query.MaxFrame` is exported (`4 MiB`), `query.TokensResult` includes optional `model`, `dtype`, `shape`, `tensor`, `scales`, `tensorPath` JSON fields, and `FormatTokens` renders `--format vec` in TOON while keeping `--format ids` output unchanged.
- [ ] `Daemon.exportTokens` validates `Format` (`""`, `"ids"`, `"vec"`), keeps `--format ids` without opening the embedding backend, and for `--format vec` exports from resident vectors (or returns `OK: true, Partial: true, Shape: [0, 0]` when vectors are absent/disabled).
- [ ] When an inline `--format vec` response would exceed `query.MaxFrame` (or `d.vecInlineMax`), `Daemon` writes the raw `[N, D]` tensor atomically (`O_NOFOLLOW`, `0600`, `O_EXCL` + rename) under `<root>/.phonon/tmp/vec-<rand>.bin`, clears inline `Tensor`, and returns `TensorPath`.
- [ ] `<root>/.phonon/tmp/` temp tensors are cleaned on TTL expiry, daemon startup, and daemon shutdown without following symlinks outside `<root>/.phonon`.
- [ ] `phonon tokens --format vec` CLI TOON, `--json`, `--dtype`, and invalid flag/format/dtype exit codes pass, and both `go test -count=1 -race -tags notreesitter ./...` and `go test -count=1 -tags "noembed notreesitter" ./...` pass.

## Interfaces this task owns

- `query.MaxFrame`, `query.TokensResult`, `query.FormatTokens`, `Daemon.exportTokens`, `vectmp`.

## Files

- Modify: `internal/query/query.go`, `internal/query/query_test.go`
- Create: `internal/daemon/vectmp.go`
- Modify: `internal/daemon/daemon.go`, `internal/daemon/daemon_test.go`
- Modify: `internal/cli/cli_test.go`

## Test plan

`go test -count=1 -race -tags notreesitter ./...`

`go test -count=1 -tags "noembed notreesitter" ./...`

Cover inline `fp16`/`int8`, forced and real `> 4 MiB` socket spillover with `unix.Mmap` verification, symlink rejection, TTL and shutdown cleanup, unavailable/noembed empty success, and CLI TOON/JSON/error outputs.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

Split into two commits: wire/daemon implementation first (4 files), then daemon/CLI tests (2 files).
