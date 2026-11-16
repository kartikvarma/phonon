# Task: File records and the file snapshot

- **id:** t2
- **slice:** find
- **status:** done

## Acceptance criteria

- [x] File ids are dense from 1 and stay stable across an incremental update.
- [x] A content change is detected by SHA-256 of the raw bytes, not by mtime.
- [x] Readers hold an immutable snapshot pointer. `Swap` does not change a pointer already taken.
- [x] The disk snapshot is `encoding/gob` version `1` under `<root>/.context-engine/snapshot/`, written by atomic rename.
- [x] A snapshot whose version is not `1` is a miss and causes a full rebuild.
- [x] This task persists file records only. Postings, symbols, and edges arrive in later slices.

## Interfaces this task owns

- `Store` — file records, the writer swap, and the versioned file snapshot.

## Test plan

`go test ./...`

Cover the `İ` length-preserving fold, the `Swap` isolation test, a bad snapshot version, and a second build that rereads only the file whose bytes changed. Spec: [docs/design/02-store.md](../../docs/design/02-store.md).

## Notes

ASCII folding is in place. Do not use `strings.ToLower`.
