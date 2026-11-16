# Task: Flat binary snapshot codec v2 and unix.Mmap zero-copy postings

- **id:** t16
- **slice:** mmap-store
- **status:** done

## Acceptance criteria

- [x] `manifest.gob` keeps `Version: 1` (`PayloadSHA256`, `Phase`) while `files.gob` encodes the flat binary v2 arena (`CTXENG\x00\x02` header, deduplicated string arena, fixed-stride file/symbol/edge/trigram tables, and delta-varint postings).
- [x] `openMmapBase` maps `files.gob` read-only (`PROT_READ | MAP_SHARED`), verifies SHA-256 and section/trigram bounds, decodes records, and keeps postings unmaterialized when trigram count exceeds 4096.
- [x] `Snapshot.PostingIDs` binary-searches the mapped trigram index and decodes delta-varint file IDs on demand; `search.intersect` queries `view.PostingIDs(gram)`.
