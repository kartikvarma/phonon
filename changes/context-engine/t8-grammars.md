# Task: Grammar cache and tree-sitter extraction

- **id:** t8
- **slice:** symbols
- **status:** done

## Acceptance criteria

- [x]  Grammars come from one pinned tree-sitter-language-pack release. Only languages whose extensions appear are downloaded.
- [x]  Cache path is `os.UserCacheDir()/context-engine/grammars/<pack-version>/`, shared across worktrees, not inside the worktree.
- [x]  Download may overlap the trigram pass. Extraction waits until trigrams are done and that language's download has finished or failed.
- [x]  Extraction uses `tags.scm` captures. A grammar with no `tags.scm` yields the file container only and is not an error.
- [x]  A failed or offline download sets the unavailable sentence on `message` and uses the regex outline for that language. Search results already published stay valid.
- [x]  A parser panic does not fall through to the regex outline.
- [x]  Tests inject a fake downloader and do not touch the network.

## Interfaces this task owns

- `GrammarCache` — pin, download, and load one language parser.
- `Extractor` — the tree-sitter path over `tags.scm`.

## Test plan

`go test ./...` with a fake downloader.

Cover a grammar failure that still publishes trigrams, and a same-file extracted call edge versus an unresolved edge when a name is defined twice. Spec: [docs/design/05-symbols.md](../../docs/design/05-symbols.md) and the grammar section of [docs/design/01-indexer.md](../../docs/design/01-indexer.md).

## Notes

Relative resolution of `./` and `../` is t9. This task records the references the grammar captured.
