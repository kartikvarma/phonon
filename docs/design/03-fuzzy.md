# Fuzzy finder

The fuzzy finder ranks paths and symbol names by subsequence. Every query character must appear in order. A missing or transposed character is a miss. This is the file-picker behavior, not edit distance.

The finder reads `FileRecord` and `Symbol` values from a store snapshot. It does not read file bytes.

Related: [store](02-store.md), [query API](06-query-api.md).

## Contract

```mermaid
classDiagram
  class FuzzyFinder {
    +Find(view, query, scope, limit) FuzzyHits
  }
  class FuzzyHit {
    +kind string
    +path string
    +name string
    +line int
    +symbolKind string
    +positions int
    +score int
  }
  FuzzyFinder --> FuzzyHit
```

`scope` is `path`, `symbol`, or `both`. `kind` on a hit is `path` or `symbol`. `positions` are byte offsets into `path` for a path hit, and into `name` for a symbol hit. `limit` defaults to 50 and is capped at 200.

An empty query, or a query that is only spaces, returns the first `limit` paths in path order and does not score symbols.

## Query normalization

Trim space. Split on spaces into terms. Drop empty terms. Terms are combined with AND: a candidate must match every term. The score is the sum of the term scores.

Each term is matched against the ASCII-folded target. The original term is kept only for the exact-case bonus. Folding is the same in-place `A–Z` map as the store, so indexes refer to the unfolded string.

## Two alignments

For one term and one target the finder builds two alignments and keeps the one with the higher score. Ties prefer the alignment with more positions at or after `nameStart`, then the later alignment.

Early alignment: scan left to right and record the earliest index of the last term byte. From that index, scan right to left and take the rightmost legal position of each preceding term byte. Late alignment: scan right to left and record the latest index of the first term byte. From that index, scan left to right and take the leftmost legal position of each following term byte.

```mermaid
flowchart TD
  q[Term and target]
  q --> exists{Subsequence exists}
  exists -->|no| miss[Score zero]
  exists -->|yes| early[Early alignment]
  exists -->|yes| late[Late alignment]
  early --> score[Score both]
  late --> score
  score --> pick[Keep the higher score]
```

`a/b/c/abc.go` queried with `abc` produces a gappy early alignment on the directory letters and a consecutive late alignment on the basename. The late score wins, and the positions highlight `abc.go`.

These two greeds are not a full dynamic program. A target with three or more competing clusters can still highlight a non-optimal cluster. That limit is accepted for version one. Paths are short, and the basename bonuses cover the usual miss.

## Score

Applied to the chosen positions. `prev` starts unset, so the first position takes no gap and no consecutive bonus.

| Rule | Delta |
|---|---|
| Position is the previous position plus one | +12 |
| Otherwise, after the first position | minus `min(index - prev, 12)` |
| Position is at or after `nameStart` | +14 |
| Position is 0, or the previous byte is `/`, `_`, `-`, `.`, space, or `@` | +16 |
| Original byte is `A–Z` and the previous original byte is `a–z` | +14 |
| Original byte equals the unfolded query byte | +4 |
| Whole term is a substring of the basename | +40, and +20 more when it is a prefix |
| Path length | minus `len(path) / 8` |
| Each `/` in the path | −2 |

Symbol targets use `nameStart = 0`, so every hit is "in the name" and the basename substring bonus applies to the whole name. The length and slash penalties still use the symbol's file path, which keeps a shallow file ahead of a deep file when the names score the same.

`Find` on scope `both` merges path hits and symbol hits, sorts by score descending, then by path, then by line, and cuts at `limit`.

## Concurrency

Under 4096 candidates the scan is single-threaded. At 4096 or more, the candidate slice is split across `runtime.NumCPU()` workers. Each worker keeps a heap of `limit` hits. The merge sorts those heaps only. Workers do not append every match.

```mermaid
sequenceDiagram
  participant Query as Query API
  participant Fuzzy as Fuzzy finder
  participant Store

  Query->>Fuzzy: Find query limit
  Fuzzy->>Store: View file list or symbols
  Store-->>Fuzzy: snapshot pointer
  par each worker
    Fuzzy->>Fuzzy: score chunk into a heap of limit
  end
  Fuzzy->>Fuzzy: merge heaps and cut
  Fuzzy-->>Query: hits
```

## Tests

- `abc` against `a/b/c/abc.go` highlights the basename, not the three directories.
- `fb` against `f_box/fooBar.go` scores the camelCase pair inside `fooBar` above the `f_box` pair.
- `st git` matches `git_status.go`. The terms are not concatenated.
- A one-character query on a list longer than `limit` allocates only a bounded number of hit structs per worker. The test checks the returned length and that a known best path is present.
- `İ` in a path does not panic and does not shift later indexes.
