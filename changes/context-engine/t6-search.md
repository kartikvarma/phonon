# Task: Confirm, snippets, and search

- **id:** t6
- **slice:** search
- **status:** done

## Acceptance criteria

- [x] Candidates are confirmed by reading the file. The confirm budget and the scanned-path budget are 2000 files, then the hits are ranked.
- [x] A literal shorter than 3 bytes, or a regex with no required literal, uses the parallel scan and sets `scanned`.
- [x] Snippets are `{pre, mid, post}` within the rune budget and stay valid UTF-8. Default TOON shows `mid`. `--full` adds `pre`, `post`, and `symbol`.
- [x] `context-engine search` waits until trigrams are queryable unless `--partial` is set. `partial` on a search result tracks the trigram pass.
- [x] An empty result prints `count: 0` and `hits[0]:` and exits 0.
- [x] Default columns are `path`, `line`, `def`, `mid`. Until the symbols slice, `def` is false.

## Interfaces this task owns

- `Searcher` — confirm, scan, snippet, and rank.
- `QuerySearch` — the search operation, CLI, and socket request.

## Test plan

`go test ./...`

Cover case-insensitive `Foo`, the 2-byte scan, regex with and without a required literal, the 300-rune snippet, and `cancelled` when the client disconnects before the file list is published. Spec: [docs/design/04-search.md](../../docs/design/04-search.md).

## Notes

Ranking that prefers a defining line is finished in the symbols slice, when `DeclLine` exists.
