# Store

The store is the in-memory snapshot readers query, plus the code that loads and saves that snapshot. It does not walk the disk and it does not score matches.

Related: [indexer](01-indexer.md), [fuzzy finder](03-fuzzy.md), [content search](04-search.md), [symbol graph](05-symbols.md).

## Records

```mermaid
classDiagram
  class Snapshot {
    +files FileRecord
    +symbols Symbol
    +edges Edge
    +postings Posting
    +phase string
  }
  class FileRecord {
    +id uint32
    +path string
    +size int64
    +mtime int64
    +hash bytes
    +trigrammed bool
    +symbolled bool
    +lower string
    +nameStart int
  }
  class Symbol {
    +id uint64
    +fileId uint32
    +name string
    +kind string
    +startLine int
    +endLine int
    +sig string
    +spanKnown bool
  }
  class Edge {
    +kind string
    +from uint64
    +to uint64
    +confidence string
    +unresolved string
  }
  class Posting {
    +trigram uint32
    +fileIds uint32
  }
  Snapshot --> FileRecord
  Snapshot --> Symbol
  Snapshot --> Edge
  Snapshot --> Posting
```

`FileRecord.lower` is the ASCII-folded path. Folding maps `A–Z` to `a–z` and leaves every other byte alone, so `len(lower) == len(path)` and indexes line up with the original path. `nameStart` is the byte index of the basename inside `path`.

`Symbol.id` is `(uint64(fileId) << 32) | local`. It is unique inside one snapshot. It is not stable across a swap that rewrites that file. Callers must not cache ids across requests.

`Symbol.sig` is the first line of the declaration with leading and trailing whitespace removed, cut at 200 runes. `spanKnown` is false for regex outlines, and `endLine` then equals `startLine`.

`Edge.kind` is `contains`, `imports`, `calls`, `extends`, or `implements`. `confidence` is `extracted` or `inferred`. An unresolved reference keeps `to` at 0 and puts the raw name in `unresolved`. A resolved edge has a non-zero `to` and an empty `unresolved`.

`Posting.trigram` packs three bytes of the ASCII-folded file as a big-endian value in the low 24 bits. `fileIds` is a sorted, unique, ascending list. Postings store no byte offsets. The confirm scan in content search proves the literal.

File ids are dense from 1. Id 0 is reserved and never assigned. An incremental update keeps the id of a path that remains. A full rebuild may renumber. Paths are unique. The file slice is sorted by path so a path lookup is a binary search.

Symbol local 0 is the file container, kind `file`, not a declaration from source. Declaration locals start at 1. A container id is `(uint64(fileId) << 32)`.

## Readers and the writer

```mermaid
classDiagram
  class Store {
    +Load(dir) bool
    +Save(dir)
    +Close()
    +PublishFiles(files)
    +Swap(update)
    +View() Snapshot
  }
  class Update {
    +upserts FileUpdate
    +deleted uint32
  }
  Store --> Snapshot
  Store --> Update
```

`View` copies the current snapshot pointer under a read lock and returns it. Callers use that pointer without holding the lock. `PublishFiles` installs a new snapshot whose file list is complete and whose `phase` is `indexing`. `Swap` of trigrams moves the phase to `symbols`. `Swap` of a symbol batch leaves the phase at `symbols` until every eligible file has been visited, then sets `ready`. A file record carries `trigrammed` and `symbolled` so a partial query can see which files are done.

An incremental update builds the next snapshot from the previous one: delete the old postings, symbols, and edges for the affected file ids, then add the new ones. The previous snapshot pointer stays immutable for readers who already loaded it.

## Snapshot on disk

Directory: `<root>/.context-engine/snapshot/`.

```mermaid
sequenceDiagram
  participant Daemon
  participant Store
  participant Disk as SnapshotDir

  Daemon->>Store: Load
  Store->>Disk: read manifest
  alt version matches
    Disk-->>Store: files symbols edges postings
    Store-->>Daemon: true
  else missing or wrong version
    Store-->>Daemon: false
  end
```

The manifest `manifest.gob` keeps `version` `1` with `PayloadSHA256` and `phase`. A different version, a truncated file, or a hash mismatch between the manifest and `files.gob` causes `Load` to return false and leave memory empty. `Save` writes a temporary directory beside the snapshot and renames it into place after the payload is flushed, so a crash does not leave a half-written directory that would load.

`manifest.gob` uses `encoding/gob`. The payload `files.gob` uses binary format v2 (`CTXENG\x00\x02` header, deduplicated string arena, fixed-stride file/symbol/edge/trigram tables, and LEB128 delta-varint posting lists). `Load` maps `files.gob` read-only via `unix.Mmap`, verifies its SHA-256 and section bounds, and serves `Snapshot.PostingIDs(gram)` lazily when the trigram table exceeds 4096 entries (while materializing `Snapshot.Postings` for small snapshots).

On mmap-backed snapshots, `Store.Swap` records invalidated base file IDs in an immutable copy-on-write `Bitset` and merges updated file trigrams into an in-memory `delta` map without decoding untouched base postings. `Save` compacts `(base \ deleted) ∪ delta` back into a clean binary v2 payload and swaps large or overlay snapshots to the fresh mapping.

`Save` runs when the phase first becomes `symbols`, so a restart can load trigrams without repeating the text pass. It runs again after symbol batches and other incremental swaps, coalesced to at most once every 2 seconds, and on shutdown from `symbols` or `ready`. A failed save increments the indexer error counter and leaves the in-memory snapshot in place. A snapshot loaded during `symbols` resumes symbol extraction for files that are not `symbolled`.

## Tests

- ASCII fold keeps the length of a path that contains `İ` and non-English bytes, and `nameStart` still indexes the basename.
- `Swap` is invisible to a reader that already took `View`: the old pointer does not gain the new symbol.
- A snapshot with `version` other than `1` loads as a miss.
- Posting file ids round-trip in sorted order.
