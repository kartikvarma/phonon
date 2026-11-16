# Task: Map file and line fields

- **id:** t15
- **slice:** fast-index
- **status:** done

## Acceptance criteria

- [x] `symbols.MapSymbols` returns matched signatures along with their `store.Symbol` records while preserving `symbols.Map` and `TestMapTinyBudgetPrefersTheNamedFile`.
- [x] `daemon.symbolMap` populates `resp.Symbols` alongside `resp.Lines`.
- [x] `query.FormatMap(resp, fields...)` keeps default `lines[N]:` TOON output when `fields` is empty and renders `symbols[N]{...,sig}:` when `--fields` requests columns from `path,line,kind,name`.
- [x] `cli.runMap`, `mcp.go`, and `skills/context-engine/SKILL.md` support and document `--fields path,line`.
