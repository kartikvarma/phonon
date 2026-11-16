# Content search

Content search answers "where does this text appear?" It uses trigram postings to pick candidate files, then reads those files to confirm the match and build a snippet. A query that cannot be filtered by trigrams uses a parallel byte scan of the parseable files.

Related: [store](02-store.md), [indexer](01-indexer.md), [symbol graph](05-symbols.md).

## Contract

```mermaid
classDiagram
  class Searcher {
    +Trigrams(folded) TrigramSet
    +Search(view, opts) SearchResult
  }
  class SearchOpts {
    +query string
    +regex bool
    +caseSensitive bool
    +word bool
    +glob string
    +maxFiles int
    +maxPerFile int
    +partial bool
  }
  class SearchHit {
    +path string
    +line int
    +pre string
    +mid string
    +post string
    +def bool
    +symbolId uint64
  }
  class SearchResult {
    +hits SearchHit
    +partial bool
    +scanned bool
    +truncated bool
  }
  Searcher --> SearchHit
  Searcher --> SearchResult
```

Defaults: `maxFiles` 200, `maxPerFile` 50. Caps: 500 files and 100 hits per file. `def` is true only for a literal query that is a single identifier (`^[A-Za-z_$][\w$]*$`) when `DeclLine` says the matched line declares that identifier. Regex queries and literals that are not identifiers leave `def` false. `symbolId` is set when a symbol in that file contains the line and `spanKnown` is true. Otherwise it is 0.

`scanned` is true when the trigram filter was not used and the worker pool read files until the cap or the tree was exhausted. `truncated` is true when more files matched than `maxFiles`. `partial` on a search result is true only while trigrams are incomplete (`walking` or `indexing`), or when the caller asked for a partial view. It does not track the symbol pass. Search refuses a snapshot still in `walking`. During `indexing` it runs only when `opts.partial` is set, and it searches files already marked `trigrammed`. From `symbols` onward the trigram set is complete and search does not wait. `symbolId` is set only when that file is `symbolled` and a known span contains the line.

## Trigrams

The indexer passes the raw file bytes. The search component ASCII-folds a scratch copy and emits every overlapping 3-byte window. Windows are stored as the `uint32` described in the store. The set for one file is unique. Files that are not parseable contribute no trigrams.

A literal query shorter than 3 bytes has no trigram. It sets `scanned` and uses the worker pool.

A literal of length 3 or more is folded the same way when `caseSensitive` is false. Each overlapping trigram is looked up via `Snapshot.PostingIDs(gram)`. The candidate set is the intersection of those posting lists, further limited by the glob. Intersection is empty means there are no hits and no file is read.

```mermaid
sequenceDiagram
  participant Query as Query API
  participant Search as Content search
  participant Store
  participant Disk as Worktree

  Query->>Search: Search literal
  Search->>Store: postings for each trigram
  Store-->>Search: intersected file ids
  Search->>Disk: read each candidate
  Disk-->>Search: bytes
  Search->>Search: confirm, snip, attach symbol
  Search-->>Query: ranked hits
```

Confirmation folds the file into a reusable worker buffer with the same ASCII map when the query is case-insensitive, fast-rejects whole buffers with `bytes.Index`, and scans lines with `bytes.IndexByte` without allocating per-line strings unless a line matches. The fold does not change length, so the indexes are the original indexes. Case-sensitive confirmation searches the original bytes directly.

A posting intersection can include a file whose trigrams are present but not consecutive. Confirmation drops that file.

## Regex and word match

`word` wraps the query as a whole word. `regex` compiles the query as RE2. An invalid pattern returns `invalid_query` and does not scan.

Before a regex scan, the searcher looks for a literal run that every alternative must contain, outside optional groups. When that run is at least 3 bytes, those trigrams intersect first and the regexp runs only on the candidates. When no such run exists, `scanned` is set and the worker pool reads every parseable file that passes the glob.

The glob is a path pattern relative to the root. `*`, `?`, and `**` are supported. A glob containing a `..` segment or an absolute path is `invalid_query`.

## How many files are read

Trigram confirmation reads every candidate when the intersection has at most 2000 files. It ranks those hits and returns at most `maxFiles`. `truncated` is set when the ranked list was cut, or when the intersection was larger than 2000. An intersection larger than 2000 confirms the first 2000 paths in path order and ranks only that subset. The response is the best of that subset, not a claim about the rest of the tree.

A scanned query reads at most 2000 parseable files in path order, ranks the hits it found, and cuts to `maxFiles`. `truncated` is set when files remained unread. `scanned` is set on this path.

## Worker pool

Used for short literals and for regexes with no required literal. One reusable buffer per worker, grown to the file size and dropped when its capacity passes 1 MiB so one large file does not stick to the worker. The 2000-file read cap is shared. The API sorts by the ranking rules and cuts to `maxFiles`.

```mermaid
sequenceDiagram
  participant Search as Content search
  participant Pool as Worker pool
  participant Disk as Worktree

  Search->>Pool: parseable files in path order
  loop until cap or done
    Pool->>Disk: read into worker buffer
    Disk-->>Pool: bytes
    Pool->>Pool: reject with bytes.Index or run regexp
    Pool->>Pool: snip matching lines
  end
  Pool-->>Search: hits
```

The fast reject runs only for literals: `bytes.Index` on the folded or original buffer before any line split. A miss does not allocate a line.

## Snippets

Each hit is split into the text before the match, the match, and the text after it. Offsets are not returned. The client never has to reconcile Go bytes with UTF-16.

Constants: lead 32 runes, keep 16 runes, max 240 runes for the whole snippet.

- Strip leading spaces and tabs from `pre`.
- When `pre` is longer than 32 runes, keep the last 16 and prefix `…`.
- When `mid` is longer than 240 runes, cut it and append `…`.
- `post` receives the remaining rune budget. An empty budget clears `post`.
- Strip trailing spaces and tabs from `post`.
- Cuts are on rune boundaries, never in the middle of a UTF-8 sequence.

Line numbers are 1-based. A match on a line longer than 1 MiB is skipped so a minified blob cannot dominate the result.

## Ranking

Hits are ordered by these keys, in order:

1. `def` true before false.
2. The query is a substring of the basename, before it is not. For a regex, this key is skipped.
3. Fuzzy score of the path against the literal query, using the path scorer. Skipped for regex.
4. Path ascending, then line ascending, then match start.

That order is stable for the same snapshot.

## Tests

- A file that contains the three trigrams of `abc` but not the consecutive literal is not a hit.
- A case-insensitive query `Foo` matches `foo` and the `mid` text preserves the original case.
- A 2-byte query sets `scanned` and still returns a known line.
- A regex with no required literal sets `scanned`. A regex with a required literal `hmac` does not read a file that lacks that literal.
- A line of 300 runes comes back with `pre`, `mid`, and `post` within the 240-rune budget and valid UTF-8.
- Ranking places a defining line ahead of an earlier path that only mentions the name.
