# Code review: latent-export vs origin/dev

Review of branch `latent-export` before a pull request into `dev`.
Merge-base: `9df7eba97b0e2783d370e05ed50904ef85e9f82c` (`origin/dev`).
Working tree was clean at `cf3df92`. Line numbers refer to that commit.

Commits:

- `4d7e828` docs: plan latent-export slice (t33-t35)
- `8a5bde8` feat: gather raw fp16 and int8 tensors from vectors.bin
- `ec16088` feat: export fp16 and int8 latent tensors in TokenExporter
- `057262d` feat: wire latent tensor responses and tmp mmap spillover
- `cf3df92` test: cover latent tensor export, tmp spillover, and CLI

15 files changed, 1630 insertions(+), 49 deletions(-).
Issue counts at first pass: 2 bugs, 1 low, 3 suggestions. Open: all of them.

Second pass reviewed `4759f78` and `4353ea8` on top of `cf3df92`. Working tree was clean at `4353ea8`. Issues 1–6 are resolved and locked by tests. Open now: none. The original descriptions and suggestions are unchanged.

Fix every issue whose status is `open`. Update that issue's status to `resolved` when the change and a test that locks the behavior are in place. Leave the description and suggestion as written so the review record stays intact.

Verify with:

```sh
go vet -tags notreesitter ./...
go test -count=1 -race -tags notreesitter ./...
go test -count=1 -tags "noembed notreesitter" ./...
go build -tags notreesitter -o phonon ./cmd/phonon
```

The full suite was not run for this review.

## Summary

`latent-export` adds `phonon tokens --format vec`. `vectors.Set.Gather` copies stored fp16 and int8 rows, `TokenExporter` selects up to the budget across three tiers, and the daemon inlines the tensor or writes `<root>/.phonon/tmp/vec-<rand>.bin` when the socket frame would exceed 4 MiB.

t33 and t34 match their acceptance criteria. Gather validates dtype, empty hashes, a nil set, overflow, and missing hashes, and keeps the set alive while copying mmap bytes. Export defaults dtype to fp16, keeps the ids path on `Packer`, returns an empty success when the view, vectors, or query is missing, ranks with `LexicalHits` and `rankWithFiles`, falls back to `SymbolID == 0` file windows, and emits `[N, D]` rows with one span per row. Temp files are created with `O_EXCL|O_NOFOLLOW` and mode `0600`, and cleanup refuses a symlinked `tmp` directory. CLI tests cover vec TOON, `--json` with `--dtype int8`, and invalid format, dtype, and flag exits.

Two t35 criteria are still open. A budget at the stated maximum of 32768 produces a span table that stays over 4 MiB after the tensor is spilled, and `WriteFrame`'s error is ignored, so the client never receives `tensorPath`. A failed embed pass sets `embedUnavailable` and leaves the last published set in place, and `activeVectors` then answers shape `[0, 0]` instead of exporting those resident rows.

`changes/changes.yml` has the slice at `review` and tasks t33–t35 at `done`. t33 and t34 match the code. t35 should stay open until Issues 1 and 2 are fixed. `docs/design/08-tokens.md` already describes inline versus `tensorPath`. `docs/design/06-query-api.md` still says every response is cut to 4 MiB before framing and does not list the `tokens` operation. `README.md` does not list `tokens`.

Second pass: `spillVecResponse` trims rows until the post-spill JSON fits (`internal/daemon/vectmp.go:46`), `activeVectors` keeps a resident set when `embedUnavailable` is set (`internal/daemon/daemon.go:1564`), spills and cleanup `openat` from a pinned root fd (`internal/daemon/vectmp.go:101`), `tokenizer` and `ids` are no longer `omitempty`, spill uses the marshaled size, and `handleConn` is in the `Serve` wait group. Locking tests passed: `TestExportTokensVecMaxBudgetFrameTrim`, `TestExportTokensVecUsesResidentSetWhenEmbedUnavailable`, `TestWriteVecTmpRejectsMidFlightStateDirSymlinkSwap`, `TestNeedsTensorSpillExactFrameBoundary`, `TestShutdownWaitsForInFlightWriteVecTmpBeforeCleanup`, and `TestFormatTokensVecInlineAndSpilled`. `go test -count=1 -tags notreesitter ./internal/daemon ./internal/tokens ./internal/query ./internal/vectors` passed. Close-out verification also passed: `go vet -tags notreesitter ./...`, `go test -count=1 -race -tags notreesitter ./...`, `go test -count=1 -tags "noembed notreesitter" ./...`, and `go build -tags notreesitter -o phonon ./cmd/phonon`.

## Issues

### Issue 1 -- Severity: bug

- File: internal/daemon/daemon.go:1619
- Description: `needsTensorSpill` writes the raw tensor and clears `Tokens.Tensor`, then `exportTokens` returns the response with `TensorPath` set. Nothing measures that response again. With the tensor removed, a `vec` response of short `a.go` spans is 367,805 bytes at the default budget of 2,048 (under the frame) and 5,996,434 bytes at the task maximum of 32,768. The same 32,768-row `int8` response with scales is 6,389,661 bytes. `query.MaxFrame` is 4,194,304 (`internal/query/query.go:25`). `WriteFrame` rejects the oversized body (`internal/query/query.go:198`) and `handleConn` ignores that error (`internal/daemon/daemon.go:212`). The client reads EOF. The temp file is already on disk and stays until TTL or the next startup. The plan and `docs/design/08-tokens.md` require an inline reply when the serialized response fits in 4 MiB and a `tensorPath` reply when it does not.
- Suggestion: After clearing `Tensor`, marshal the response that would be sent. If it still exceeds `query.MaxFrame`, drop rows from the end until shape, spans, scales, and the temp file describe the same tensor, set `Partial`, and only then return. If the trim fails, unlink the temp file and return `io_error`. Add a test that requests budget 32768, asserts the socket `Call` returns a response under `query.MaxFrame`, and checks that `TensorPath` bytes, `Shape`, and `len(Spans)` agree.
- Status: resolved

### Issue 2 -- Severity: bug

- File: internal/daemon/daemon.go:1537
- Description: `activeVectors` returns no set when `embedUnavailable` is set, even if `d.vecs` is still the last published set. A failed embed batch (`internal/daemon/daemon.go:2124`) or a failed `vectors.bin` save (`internal/daemon/daemon.go:2141`) sets that flag and returns before `d.vecs = next`, so the previous set stays resident. `exportTokens` then takes the nil-source path and answers `OK: true`, `Partial: true`, shape `[0, 0]`. t35 requires export from resident vectors. `model none` and `-tags noembed` are the disabled cases, and those already return shape `[0, 0]`.
- Suggestion: If the set is non-nil, non-empty, and the model and width still match, return it. `vectorHits` already returns no hits and `partial` when the backend is unavailable, so ranking stays lexical and `Partial` stays true. Add a daemon test that publishes a set, sets `embedUnavailable`, and checks that `tokens --format vec` still returns that set's rows with `Partial: true`.
- Status: resolved

### Issue 3 -- Severity: low

- File: internal/daemon/vectmp.go:48
- Description: A spill does not create the file from a directory fd pinned for the whole path. `writeVecTmp` calls `ensureStateDir`, then `ensureDir(root+"/.phonon/tmp")` (`internal/daemon/daemon.go:1756` uses `os.Mkdir`), then `unix.Open` on that path. `O_NOFOLLOW` and `stateDirMatches` (`internal/daemon/daemon.go:1811`) apply to the last component. `Lstat` and `Mkdir` still walk ancestor symlinks, and `SameFile` then succeeds for the directory that walk reached. `cleanupTmp` (`internal/daemon/vectmp.go:100`) has the same shape for `<root>/.phonon`. Replacing `.phonon` with a symlink after `ensureStateDir` returns, or replacing the worktree directory before a TTL sweep, makes this uid create or `Unlinkat` `vec-*` names outside the original tree. The file mode stays `0600`, so this does not let another uid read the tensor. The static case the tests cover (`tmp` itself is a symlink) still fails closed.
- Suggestion: From a directory fd for the worktree root, `openat` each component of `.phonon` and `tmp` with `O_NOFOLLOW`, and only `mkdirat`, `openat`, `unlinkat`, and `renameat` relative to that fd. Add a test that swaps `.phonon` for a symlink to an outside directory between the state-dir check and the create, and asserts the outside tree is unchanged.
- Status: resolved

### Issue 4 -- Severity: suggestion

- File: internal/query/query.go:161
- Description: `TokensResult.Tokenizer` and `IDs` gained `omitempty` in this slice (`internal/query/query.go:165` for `IDs`). An empty `--format ids` JSON body used to include `"ids":[]` and `"tokenizer"`. Those keys are now omitted when empty. TOON still prints `ids[0]:`. Non-empty ids JSON is unchanged.
- Suggestion: Keep `omitempty` off `tokenizer` and `ids` so an empty ids export matches the previous JSON, and cover that body in `query_test.go`.
- Status: resolved

### Issue 5 -- Severity: suggestion

- File: internal/daemon/vectmp.go:39
- Description: `needsTensorSpill` spills when `((len(tensor)+2)/3)*4+64KiB` exceeds `query.MaxFrame`, before `json.Marshal`. Some responses that would still fit in the frame are written to disk instead.
- Suggestion: Decide spill from the marshaled response size. Keep the raw-size check only as a guard that skips marshaling a tensor that cannot fit.
- Status: resolved

### Issue 6 -- Severity: suggestion

- File: internal/daemon/daemon.go:176
- Description: `Serve` waits for `Build` and `tmpLoop`, then `cleanupTmp(true)` runs. `handleConn` is not in that wait group (`internal/daemon/daemon.go:201`). A `writeVecTmp` that finishes after shutdown cleanup leaves `vec-*.bin` until the next startup.
- Suggestion: Wait for in-flight `handleConn` calls before the shutdown `cleanupTmp(true)`, or have `writeVecTmp` no-op once shutdown cleanup has started. Lock it with a test that cancels `Serve` during `writeVecTmp` and asserts the tmp directory has no `vec-*.bin`.
- Status: resolved

## Ponytail

`internal/tokens/export.go:317`: shrink: rank prelude copied from `pack.go`. One helper that returns ranked rows, file rank, and partial.

`internal/tokens/export.go:408`: shrink: calls/imports neighbor walk copied from `pack.go`. One helper. Vec must keep neighbors that have an empty signature.

`internal/tokens/export.go:484`: shrink: the same five-key sort as the ids path in `export.go`. One function.

`internal/tokens/export.go:69`: delete: `TokensResult.TensorPath` is never set. The path lives on `query.TokensResult`.

net: -83 lines possible.

## OWASP

Web and API checklists were run against this diff. Issues are cited above. Skipped rows:

| ID | Reason |
|---|---|
| A01, A04 | Issue 3 |
| A02 | No passwords or stored secrets. Spill names use `crypto/rand`. The socket stays mode `0600`. |
| A03 | `format` and `dtype` are allowlisted. Search does not shell out. TOON cells go through `EscapeTOON`. |
| A05 | No debug switch, HTTP headers, or directory listing. Errors are a code plus a message. |
| A06 | This diff does not change `go.mod`. |
| A07 | No login or session. Access remains the existing mode `0600` Unix socket. |
| A08 | No new CI, pickle, or yaml load. The request is size-capped JSON into a struct. |
| A09 | Tensor bytes are not logged. This socket has no separate authz-failure path. |
| A10 | No outbound URL. The query is embedded locally. |
| API1 | One worktree and one uid. The request cannot name another owner's tensor. Spill files are mode `0600`. |
| API2 | No bearer token or login. The socket mode is unchanged. |
| API3 | `tensorPath` is server-generated. Extra request JSON fields are not decoded into `Request`. |
| API4 | The socket body is capped at 4 MiB, the row count at 32768, and the width at the model width. |
| API5 | No admin versus user operations. |
| API6 | No shared buy, invite, or reset flow. The caller is the socket owner. |
| API7 | No user-supplied URL is fetched. |
| API8 | Unix-socket errors have no stack trace and no CORS. |
| API9 | `tokens` already exists. `--format vec` is the documented CLI format, not a second listener. |
| API10 | No third-party HTTP response is trusted. |
