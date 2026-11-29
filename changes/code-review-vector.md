# Code review: vector-store vs origin/dev

Review of branch `vector-store` before a pull request into `dev`.
Merge-base: `19725d17515eeb340712e21ea1140b56cefc1943`.
Working tree was clean. Line numbers are the post-change files at `3afa771`.

Commits:

- `a80ced3` Plan the vector-store slice and add the ort-session slice.
- `9e8d717` t24: add the AST chunker and chunk hashes
- `2b2077e` t25: add the vectors.bin codec and mmap VectorStore
- `0516aeb` t26: add the non-blocking daemon embedding phase
- `50778e2` vectors: reject symlinks/FIFOs/huge dims and simplify encoding
- `3afa771` store,daemon: reject symlinked snapshot dir, enforce 0700/0600, shrink embedPass
- `8ee6088` vectors,store: preserve encoded rows on reuse, fsync vectors.bin, keep prev snapshot payload
- `2e0cf70` daemon: resolve code-review-vector issues (prefetch retry, lossless reuse, save/width errors)

14 files changed, 1676 insertions, 50 deletions.
Issue counts at first pass: 1 bug, 3 suggestions, 0 nits.

Second pass reviewed `8ee6088` and `2e0cf70` (`3afa771`..`2e0cf70`). 7 files changed, 598 insertions, 21 deletions. Line numbers on Issue 5 are the files at `2e0cf70`. Issues 1, 2, and 4 stay resolved. Issue 3 is only partly fixed; the remainder is Issue 5.
Open now: 1 bug.

Fix every issue whose status is `open`. Update that issue's status to `resolved` when the change and a test that locks the behavior are in place. Leave the description and suggestion as written so the review record stays intact.

Verify with:

```sh
go test -race -tags notreesitter ./...
go build -tags notreesitter -o phonon ./cmd/phonon
```

## Summary

The slice adds symbol and line-window chunking, a little-endian `vectors.bin` mmap store, and a daemon embedding pass that batches 16 chunks and does not block `find`, `search`, or symbol queries. Chunk bounds, the on-disk section layout, hash reuse, and replacing a mapped file by rename all look correct. The hole that matters is the prefetch path: a live download lock skips the pass and never schedules another, so after the lock clears a configured model neither embeds nor reports embeddings unavailable. Startup also always rebuilds the set from fp16-decoded values, so a read error or a failed save can drop or fail to persist chunks while status still looks successful.

Second pass: Issues 1, 2, and 4 are fixed and locked by tests. A live prefetch lock requeues the pass and, once the lock drops with no further file events, the daemon either embeds or reports embeddings unavailable; hash hits copy encoded rows, a non-`IsNotExist` read keeps the previous rows, and an unchanged restart leaves `vectors.bin` byte-identical; a wrong-width batch or a failed `vectors.Save` stays unavailable with zero embed counts, and the temp file is fsynced before rename. Issue 3's `Load` fallback and the rollback from an already-consistent `files.gob` work, but the next `Save` deletes that fallback before the new manifest is committed. The dominant remaining risk is that a torn snapshot (bad `files.gob`, good `files.gob.prev`) becomes unrecoverable on the healing save `Build` runs at startup.

## Issues

### Issue 1 -- Severity: bug
- File: internal/daemon/daemon.go:1660
- Description: `embedPass` returns immediately when `embed.DownloadStatus` reports an active prefetch, and nothing schedules another pass when the lock clears. `Build` calls `embedPass(ctx, nil)` once after symbols (line 321). `embedLoop` only wakes on `embedKick`, and it already swaps out `embedDirty` before the call (lines 1617-1622), so a quiet-window pass that hits the lock throws those file ids away. `embedUnavailable` stays false on this path, and the unavailable suffix is added only when that flag is set (lines 669-671). After the lock disappears, status is therefore `Index ready.` with no `filesEmbedded` / `chunksEmbedded`, even though the configured model is not `none` and `OpenBackend` still cannot create a session. The design sequence (daemon starts embedding once the prefetch lock is released) never runs, and a file edit whose 750 ms timer fired during the download is not retried. `TestStatusReportsLivePrefetch` holds the lock for the whole test and only checks the downloading message, so it passes while this remains.
- Suggestion: On a live lock, put the pass back (a full rebuild when `dirty` was nil, otherwise the same ids) and re-arm `embedKick` after `embedQuiet` instead of returning. When the lock clears, run the pass; if `openBackend` still fails, set `embedUnavailable` so the message ends with `Embeddings unavailable; using lexical and symbol index.` Add a test that releases the lock with no further file events and expects either a completed embed or that unavailable suffix.
- Status: resolved

### Issue 2 -- Severity: suggestion
- File: internal/daemon/daemon.go:1815
- Description: Every daemon start calls `embedPass` with `dirty == nil`. A successful `Load` does not switch the pass to an incremental `Swap`, so the result is always `vectors.New(...).Swap(Files: updatedFiles)`. Reused chunks come from `Lookup` (line 1747), which returns fp16-decoded float32s, and `vectors.Swap` quantizes those again (`internal/vectors/vectors.go:134`). Incremental updates of other files keep the loaded row bytes; a restart does not. Sign bits and int8 scales can change once (a value that flushes to zero loses the `f > 0` sketch bit), and `vectors.bin` is rewritten even when every hash hits. The same full replace ignores the `deleted` slice. A `Contents` error other than `IsNotExist` (lines 1728-1734) omits the file from `updatedFiles`, so its previously stored chunks are saved away. The file remains in the snapshot with the same hash, so nothing calls `markEmbed` again. `TestEmbeddingPhase` only checks that the backend is not called and that `Len`/`Files` survive reload.
- Suggestion: When the loaded set matches the model and dims, `Swap` it and carry forward any file whose read failed. On a hash hit, copy the encoded `code`/`q`/`scale`/`half` bytes instead of round-tripping through `Lookup`. Assert that a second save of an unchanged set is byte-identical, and that a non-`IsNotExist` read leaves the previous rows in place.
- Status: resolved

### Issue 3 -- Severity: suggestion
- File: internal/store/store.go:459
- Description: `Save` now renames `files.gob` into place and then renames `manifest.gob`. That preserves a sibling `vectors.bin`, but the pair is no longer one directory swap. A crash, or a failure of the second rename (the new manifest is then removed with the temp dir), leaves a payload whose SHA-256 does not match the manifest still on disk. The next `Load` rejects the hash mismatch and drops the snapshot, forcing a full reindex. The previous code swapped the snapshot directory with a `.bak` rollback.
- Suggestion: Publish one durable name last. For example, fsync the new payload, keep the previous `files.gob` until the manifest rename succeeds, and on mismatch fall back to that previous payload instead of treating the snapshot as missing.
- Status: resolved

### Issue 4 -- Severity: suggestion
- File: internal/daemon/daemon.go:1821
- Description: If `next.Save` fails, the error is logged and the pass still clears `embedUnavailable` and publishes `filesEmbedded`, `chunksEmbedded`, and `embedMs`. Status then matches a durable embed. `vectors.Save` (`internal/vectors/vectors.go:219`) also writes the temp file and renames it without an `fsync`, unlike `writeBinaryPayload`. A failed save or a power loss can leave the previous `vectors.bin` (or a short file that `Load` will reject) while the running daemon reports the new set. `Swap` also `continue`s when a vector's length is not `dims` (`internal/vectors/vectors.go:131`), so a backend that returns the wrong width silently omits those chunks and still takes this success path. The tests only `Stat` the file after a successful `FakeBackend` run.
- Suggestion: If `Save` returns an error, leave `embedUnavailable` set (or surface the save error on status) and do not report the unsaved set as embedded. `fsync` the temp file before rename. Treat a short or wrong-width `Embed` result as a failed batch instead of dropping those rows.
- Status: resolved

### Issue 5 -- Severity: bug
- File: internal/store/store.go:462
- Description: Issue 3 is only half fixed. `Load` does fall back to `files.gob.prev` when `files.gob` does not match the manifest (`readSnapshot`, lines 526-531), and a `Save` that starts from a consistent `files.gob` does roll that file back if the manifest rename fails (lines 484-487). `TestLoadFallsBackToPrevPayloadAndRollsBack` only exercises those two shapes: after the fallback assertion it deletes `files.gob.prev` and writes the good payload back over `files.gob` (store_test.go:494-496) before it blocks the manifest rename. It never calls `Save` while prev is the only matching copy. That is the state a crash between the payload rename and the manifest rename leaves behind, and it is the state the next process actually saves. `Build` always `noteDirty`s and `flushSave`s (internal/daemon/daemon.go:294-295) after `Load`. `Save` then `_ = os.Remove(prev)` (line 462) before the new manifest is in place, and links or renames the current `files.gob` — the mismatched one — into the prev name (lines 466-468). A crash after that unlink, and before the new manifest rename, leaves neither name matching the manifest. If the manifest rename itself fails, the rollback at lines 485-487 puts that bad payload back as `files.gob` and drops the prev name, so the next `Load` rejects the snapshot. Small snapshots make this worse: `readSnapshot` materializes postings and closes the prev mapping, so the good bytes exist only as that directory entry. A successful healing save rewrites the snapshot from memory and hides the hole; the failure path the new rollback claims to handle does not.
- Suggestion: If `files.gob` does not hash-match the manifest and `files.gob.prev` does, leave that prev name in place and do not link the bad payload over it. Publish the new payload, fsync the snapshot directory, then rename the manifest, and delete prev only after that rename succeeds. On the fallback path, `Load` can also replace the bad `files.gob` with the prev inode so the pair is consistent before the daemon's startup save. Extend the test to call `Save` while prev is still the sole matching payload and the manifest rename fails (directory obstruction is enough) and assert `Load` still returns the previous snapshot.
- Status: resolved
