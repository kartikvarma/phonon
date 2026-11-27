# Task: Regex outline and symbol records

- **id:** t7
- **slice:** symbols
- **status:** done

## Acceptance criteria

- [x]  Symbol extraction is queued after trigrams are published. Search does not wait for it.
- [x]  The regex outline records names for the language families in the design and records no call edges. Spans are single-line and `spanKnown` is false.
- [x]  A file container uses local id 0. Other symbols in that file use `(uint64(fileId)<<32)|local`.
- [x]  `DeclLine` is true on the declaration line and false on a later mention.
- [x]  With no grammar loaded, a `.java` fixture records the class and does not record a call edge.
- [x]  `-tags notreesitter` selects this path and does not download a parser.

## Interfaces this task owns

- `Extractor` — the regex outline. The tree-sitter path is t8.
- Symbol and edge records on `Store`, including resume of files not yet symbolled.

## Test plan

`go test ./...` and `go test -tags notreesitter ./...`

Spec: [docs/design/05-symbols.md](../../docs/design/05-symbols.md). Tests must not open a network connection.

## Notes

A parser panic does not fall through to this outline. That rule is enforced in t8. This task is the outline used when no parser is selected.
