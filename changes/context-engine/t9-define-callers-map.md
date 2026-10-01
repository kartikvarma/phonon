# Task: Define, callers, and map

- **id:** t9
- **slice:** symbols
- **status:** done

## Acceptance criteria

- [x]  Resolution handles relative `./` and `../` only. One match is an extracted edge. Zero or many matches stay unresolved. There is no module, `node_modules`, or crate resolution.
- [x]  `define`, `callers`, and `map` wait until the symbol pass has started, then return immediately with `partial: true` until the phase is `ready`.
- [x]  Several matches set `count` to 0 and fill `ambiguous` instead of guessing. `callers` depth defaults to 1 and caps at 2.
- [x]  `map` is a file graph weighted by `sqrt(refs)`, personalized PageRank, damping 0.85, 20 iterations. Default token budget is 1024 and the cap is 8192.
- [x]  CLI TOON default columns: `define` is `path,line,kind,sig`; `callers` is `path,line,name`; `map` is one signature per row.
- [x]  Search ranking prefers a defining line once `DeclLine` exists.

## Interfaces this task owns

- `Resolver` — relative import and call targets.
- `QueryDefine`, `QueryCallers`, `QueryMap` — operations and CLI.

## Test plan

`go test ./...`

Cover the relative Python import, `Map` under a tiny budget, and the defining-line rank. Spec: [docs/design/05-symbols.md](../../docs/design/05-symbols.md).

## Notes

Fuzzy symbol-name scope in `find` lands with this task, using the same scorer as paths.
