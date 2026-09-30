# Task: Trigram postings

- **id:** t5
- **slice:** search
- **status:** proposed

## Acceptance criteria

- [ ] Trigrams are overlapping 3-byte windows over ASCII-folded bytes. Postings are sorted unique file ids and store no offsets.
- [ ] The file list is already published before trigrams replace the snapshot.
- [ ] An incremental edit drops that file's postings and rebuilds them from the new bytes. Untouched files keep their ids.
- [ ] The snapshot written once the phase first reaches the trigram-complete phase includes postings. A bad version is still a full rebuild.

## Interfaces this task owns

- `TrigramIndex` — builds and stores postings for hashed files. Files that were listed but not hashed have no postings.

## Test plan

`go test ./...`

A file that contains the three trigrams of `abc` but not the consecutive literal is not selected as a candidate. Posting file ids round-trip in sorted order. Spec: [docs/design/04-search.md](../../docs/design/04-search.md) and [docs/design/02-store.md](../../docs/design/02-store.md).

## Notes

Depends on the find slice. Symbol extraction is not part of this task.
