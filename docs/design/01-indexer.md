# Indexer

The indexer discovers files, decides which bytes to read, and applies updates to the store. It does not score queries or format snippets.

Related: [store](02-store.md), [content search](04-search.md), [symbol graph](05-symbols.md).

## Contract

```mermaid
classDiagram
  class Indexer {
    +Build(root) Status
    +Apply(rel) Status
    +Status() Status
  }
  class Status {
    +phase string
    +message string
    +filesListed int
    +filesIndexed int
    +filesSymbolled int
    +grammar string
    +errors int
    +partial bool
    +loadMs int64
    +walkMs int64
    +trigramMs int64
    +symbolMs int64
    +saveMs int64
    +indexBytes int64
  }
  class Change {
    +rel string
    +kind string
    +hash bytes
  }
  Indexer --> Change
  Indexer --> Status
```

`phase` is `walking`, `indexing`, `symbols`, or `ready`.

| Phase | What is queryable |
|---|---|
| `walking` | Nothing yet. The file list is incomplete. |
| `indexing` | Fuzzy find. Trigrams are still being written. |
| `symbols` | Fuzzy find and literal search. Symbol extraction is still running. |
| `ready` | All three, for every parseable file that has been visited. |

`partial` is true until `ready`. `message` is the one line clients show to a person:

| Phase | Message |
|---|---|
| `walking` | `Indexing filenames.` |
| `indexing` | `Text index {filesIndexed}/{filesListed}. Search is partial.` |
| `symbols`, grammar download in flight | `Search ready. Symbols {filesSymbolled}/{filesToSymbol}. Downloading {language} grammar.` |
| `symbols` | `Search ready. Symbols {filesSymbolled}/{filesToSymbol}.` |
| `ready` | `Index ready.` |

`filesToSymbol` counts files that are eligible for symbols. A grammar that failed or is missing appends ` {language} grammar unavailable; names in that language use the line outline.` `grammar` names the language currently downloading, or is empty.

`Build` publishes the file list as soon as the walk finishes, writes trigrams next, and only then extracts symbols. Grammar downloads start when the walk knows which extensions exist, and they run alongside the trigram pass. Symbol extraction uses a parser only after that language's download has finished or failed. `Apply` handles one relative path after a watch event. Store writes run on a single writer goroutine. Query readers take a read lock only while swapping a pointer to an immutable snapshot. See [store](02-store.md).

## What gets listed

A listed file is a regular file under the root. The path stored is slash-separated, relative, with no leading slash and no `.` or `..` segment.

The walk skips:

- Symlinks, including a symlink to a directory. They are not followed and not listed.
- Directories named `.git`, `.hg`, `.svn`, or `.context-engine`, even when no ignore file mentions them.
- Any directory an ignore rule excludes. The walker does not descend, so a nested ignore file cannot re-include anything inside it.
- Unreadable directories. Each increments `errors` and the walk continues.

Files larger than 8 MiB stay in the file list for fuzzy find. They are not hashed, trigram-indexed, or parsed for symbols. Files whose first 8192 bytes contain a NUL byte get the same treatment: listed, not parsed.

## Ignore rules

Ignore files named `.gitignore` apply from the directory that contains them to everything under it. Parent rules are copied into the child set before the child file is added. There is no call to `git`.

Matching follows these rules:

- A later matching pattern in the same file wins over an earlier one.
- A pattern with no slash matches a name in any directory under the ignore file.
- A pattern with a slash is relative to the ignore file's directory.
- A trailing slash matches only directories.
- `!` negates a pattern. Negation has no effect on a directory that a parent rule already excluded, because that directory is not walked.
- A blank line and a line whose first non-space character is `#` are comments.
- `*` matches within one path segment. `**` matches across segments.

Fixtures cover a nested ignore, a negation of a file, a negation that fails to resurrect an excluded directory, a symlink that must not be listed, and `.context-engine` itself.

## Hashes

The content hash is SHA-256 of the raw file bytes, from `crypto/sha256`. Size is compared first. An unchanged size and hash means the file is not read again. `mtime` is not the change signal, so a timestamp-only touch does not rebuild postings.

## Grammar cache

Parsers are stored under `os.UserCacheDir()/context-engine/grammars/<pack-version>/`, not under the worktree. The pack version is a constant in this module and changes only when the dependency is bumped. Every daemon on the machine shares that directory. A cache hit opens the local binary. A miss downloads that one language from the pinned tree-sitter-language-pack release. The text index never waits on the download. See [symbol graph](05-symbols.md).

## Full build

```mermaid
sequenceDiagram
  participant Daemon
  participant Indexer
  participant Disk as Worktree
  participant Cache as Grammar cache
  participant Search
  participant Symbols
  participant Store

  Daemon->>Indexer: Build
  Indexer->>Disk: walk
  Disk-->>Indexer: regular files
  Indexer->>Store: publish file list
  par alongside trigrams
    Indexer->>Cache: open or download each language
  and
    loop each parseable file
      Indexer->>Disk: read bytes
      Disk-->>Indexer: bytes
      Indexer->>Indexer: SHA-256
      Indexer->>Search: Trigrams
      Search-->>Indexer: file trigram set
    end
  end
  Indexer->>Store: swap trigram postings
  Note over Store: phase symbols, search works
  loop symbol batches
    Indexer->>Symbols: Extract with cached parser or outline
    Symbols-->>Indexer: symbols and edges
    Indexer->>Store: swap that batch
  end
  Store-->>Daemon: phase ready
```

If a snapshot loaded and the stored hash still matches, that file is not read again. Its trigrams and symbols are kept. A hash miss, a new path, or a path missing from the snapshot is indexed. Paths present in the snapshot and absent on disk are deleted from the store before the trigram swap.

A trigram error on one file increments `errors`, logs an `ERROR` line to `<root>/.context-engine/daemon.log`, drops that file's postings and symbols, and leaves the file in the list. The daemon stays up. A symbol error does the same for symbols only. The trigrams already written for that file stay. `<root>/.context-engine/daemon.log` also records per-phase timings and snapshot payload byte sizes (`files.gob`) alongside record counts.

The symbol pass does not start until every parseable file has been through the trigram pass. Languages whose parser is already cached are extracted immediately. A language still downloading waits. Other languages do not wait for it. When the download fails, that language uses the regex outline from [symbol graph](05-symbols.md) and the status message says the grammar is unavailable.

## Watching

The watcher is `fsnotify` on every directory the walk descended into. A new directory is watched when it is created. A removed directory drops its watches and every listed path under it. When the operating system refuses another watch, that directory stays in the index, `errors` increments, and edits under it are picked up on the next `Build`.

Events for one path are coalesced for 100 ms. The coalesced event becomes `Apply`:

- Create or write: if the file is over 8 MiB or binary, update its list record and store no postings or symbols. Otherwise hash it, replace its trigrams immediately when the hash changed, drop its stale symbols, and enqueue symbol extraction. The phase returns to `symbols` until that file is extracted.
- Remove or rename away: delete the path from the store.
- Rename into the tree: treated as a create.

```mermaid
sequenceDiagram
  participant Watcher
  participant Indexer
  participant Disk as Worktree
  participant Store

  Watcher->>Indexer: write path after 100 ms
  Indexer->>Disk: stat and read
  Disk-->>Indexer: bytes or absent
  alt hash changed
    Indexer->>Store: replace trigrams and drop stale symbols
    Indexer->>Indexer: enqueue symbol extraction
  else hash unchanged
    Indexer->>Store: no write
  else path gone
    Indexer->>Store: delete path
  end
```

The writer goroutine is the only caller of `Store.Swap`. The watcher never mutates maps itself.

## Tests

- Walk fixtures for ignore, symlink, oversized file, and binary file.
- A second `Build` after a snapshot load reads only the file whose bytes changed.
- A debounced write replaces one file's trigrams before its symbols return, and leaves an untouched file's symbol ids stable. Ids still change across a swap for the edited file. See [store](02-store.md).
- With a fake downloader, a grammar failure still publishes trigrams, sets the unavailable sentence on `message`, and extracts that language with the regex outline. The test does not open a network connection.
