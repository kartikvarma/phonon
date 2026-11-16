# Task: Single-read parallel build and mtime fast-skip guard

- **id:** t13
- **slice:** fast-index
- **status:** done

## Acceptance criteria

- [x] `index.ScanMeta` walks the worktree using `Lstat` metadata only, deferring file reads and SHA-256 hashing to worker pools.
- [x] `index.ReadAndHash` opens each file once (`O_NOFOLLOW`), checks the NUL binary probe, computes SHA-256, and returns raw bytes + `Size` + `Mtime`.
- [x] `FileRecord.Mtime` guards incremental rebuilds so same-size edits with updated mtime re-index (`TestSecondBuildDetectsSameSizeEdit`) while mode-only metadata changes reuse cached records (`TestSecondBuildReusesUnchangedFile`).
- [x] `daemon.Build` parallelizes trigram indexing and streams `symbolPass` in 256-file batches while keeping live counters updated.
