# Task: Ignore rules and file-list walk

- **id:** t1
- **slice:** find
- **status:** proposed

## Acceptance criteria

- [ ] Ignore rules are implemented in-process. The walk does not shell out to `git`.
- [ ] The walk skips `.git`, `.hg`, `.svn`, and `.context-engine`, and does not follow symlinks.
- [ ] A file larger than 8 MiB, or with a NUL in the first 8192 bytes, is listed and is not hashed.
- [ ] Paths are relative to the absolute worktree root and use slashes.

## Interfaces this task owns

- `Ignore` — decides whether a relative path is walked.
- `Index` — publishes the file list for one root. This task stops at the list. It does not build trigrams or symbols.

## Test plan

`go test ./...`

Cover the ignore, symlink, oversized-file, and binary-file fixtures in [docs/design/01-indexer.md](../../docs/design/01-indexer.md).

## Notes

Spec: [docs/design/01-indexer.md](../../docs/design/01-indexer.md).
