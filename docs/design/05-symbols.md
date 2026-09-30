# Symbol graph

The symbol graph turns parseable files into symbols and edges, and renders a token-budgeted map of the worktree. It runs after the trigram index is published. Tree-sitter parsers come from a pinned tree-sitter-language-pack release and are cached per user. The regex outline covers a language the pack does not know, a download that failed, and a binary built with `-tags notreesitter`. The outline is written in this module.

Related: [indexer](01-indexer.md), [store](02-store.md), [content search](04-search.md), [query API](06-query-api.md).

## Contract

```mermaid
classDiagram
  class Extractor {
    +Extract(path, bytes) Extracted
    +DeclLine(path, line, ident) bool
  }
  class Extracted {
    +symbols Symbol
    +edges Edge
  }
  class Graph {
    +Define(view, name) Symbols
    +Calls(view, symbol, direction, depth) CallResult
    +Map(view, query, budget) string
  }
  class CallResult {
    +ambiguous Symbols
    +edges Edge
  }
  Extractor --> Extracted
  Graph --> CallResult
```

`direction` is `in` for callers and `out` for callees. `depth` defaults to 1 and is capped at 2. `budget` is a token budget, default 1024, capped at 8192. One token is four UTF-8 bytes, rounded up per line. This is an estimate, not a model tokenizer.

## Languages

There is one tree-sitter runtime and one grammar per language. The pack supplies the grammars, including Nix, and the daemon downloads only the languages whose extensions appear in the file list. Detection is by extension. When several languages share an extension, the pack's default for that extension wins.

A language with a cached parser is never outlined by regex. A parser panic, or a file the parser cannot parse, yields no declaration symbols for that file and increments the indexer error count. It does not fall through to regex. A silent fallback would mix two incompatible spans for one language. A missing tags query is not an error: the file keeps its container symbol and gains no declarations.

Extraction does not switch on node names such as `function_declaration`. Each grammar ships a `queries/tags.scm`. The extractor runs that query and reads the shared captures from the [tree-sitter tagging convention](https://tree-sitter.github.io/tree-sitter/4-code-navigation.html):

| Capture | Stored as |
|---|---|
| `@definition.function` | kind `func` |
| `@definition.method` | kind `method` |
| `@definition.class` | kind `class` |
| `@definition.interface` | kind `interface` |
| `@definition.module` | kind `module` |
| `@name` | the symbol name |
| `@reference.call` | an unresolved `calls` edge |

Any other `@definition.*` capture is stored with the suffix as its kind. A grammar whose tags file has no call captures produces definitions and no call edges. Nix is in that situation when its tags file names bindings but no calls.

## What extraction records

For each tags match the extractor emits:

- A symbol for each `@definition.*` capture, with `startLine`, `endLine`, and a known span covering the whole matched node, not only `@name`.
- A `contains` edge from the file container, and from the parent declaration when the match is nested inside one.
- An unresolved `imports` edge when the capture is `@definition.module` or `@reference.import`. The target string is the captured text.
- An unresolved `calls` edge for `@reference.call`. The callee name is `@name`, or the last selector segment when the name is `obj.Method`.
- An unresolved `implements` edge for `@reference.implementation`.

The signature is the first line of the declaration, trimmed and cut at 200 runes.

```mermaid
sequenceDiagram
  participant Indexer
  participant Extractor
  participant Grammar as TreeSitter

  Indexer->>Extractor: Extract path bytes
  Extractor->>Grammar: parse
  Grammar-->>Extractor: tree
  Extractor->>Extractor: declarations, imports, calls
  Extractor->>Extractor: resolve unique names
  Extractor-->>Indexer: symbols and edges
```

## Name resolution

Resolution runs after every file in the update has been extracted, so a callee can see symbols parsed in the same batch.

Each extracted file also gets one container symbol: local 0, kind `file`, name equal to the basename, span covering the file when the grammar parsed it. `contains` edges hang from that container.

1. Relative imports that start with `./` or `../` are resolved from the importing file's directory. The target is accepted when that relative path plus the importer's extension, or another extension of the same language, is a listed file. A unique file produces an `imports` edge with `confidence: extracted` and `to` set to that file's container symbol, id `(uint64(fileId) << 32)`. Several candidates leave the edge unresolved.
2. A call or heritage name that matches exactly one symbol in the same file becomes an `extracted` edge to that symbol.
3. Otherwise the same unique-name rule is applied to symbols in files reached by a resolved import edge.
4. Zero matches or more than one match leaves `to` at 0 and `confidence` as `inferred`. The graph does not guess among overloads.

Non-relative imports stay unresolved text. Go module paths, `node_modules`, and crate names are not resolved in version one.

## Regex outline

Used when the extension is outside the table, or when the binary is built with `-tags notreesitter`. Each supported family recognizes declarations that start a line, after optional leading whitespace where the language allows it:

| Family | Extensions | Declarations recorded |
|---|---|---|
| go | `.go` | `func`, method with a receiver, `type`, top-level `var` and `const` |
| python | `.py`, `.pyi` | `def`, `async def`, `class` |
| js | `.js`, `.jsx`, `.mjs`, `.cjs`, `.ts`, `.tsx` | `function`, `class`, `interface`, `type`, `enum`, and a `const` or `let` assigned a function |
| rust | `.rs` | `fn`, `struct`, `enum`, `trait`, `impl`, `mod`, `type` |
| jvm | `.java`, `.kt`, `.kts`, `.scala`, `.cs` | class-like declarations and methods whose line contains an access modifier |
| c | `.c`, `.h`, `.cc`, `.cpp`, `.cxx`, `.hpp`, `.hh` | `struct`, `enum`, `class`, `#define`, and a line that declares a function |
| ruby | `.rb` | `def`, `class`, `module` |
| other | everything else indexed | a line whose first keyword is `func`, `function`, `def`, `class`, `struct`, `interface`, `enum`, or `fn` |

Regex symbols set `spanKnown` false and `endLine` equal to `startLine`. The file still gets the container symbol. The only edges are `contains` from that container. Names that are the keywords `if`, `for`, `while`, `switch`, `return`, `else`, and `catch` are dropped. Lines longer than 500 bytes are ignored.

`DeclLine` is this check for one line and one identifier. Content search uses it for `SearchHit.def`. It returns true only when the line declares that identifier, not when the identifier merely appears on a declaration line.

## Define, callers, map

`Define` returns every symbol whose name equals the query, path order then line order. It does not fuzzy-match. Fuzzy name lookup is `Find` with scope `symbol`.

`Calls` requires one symbol. When the name matches several symbols, `CallResult.ambiguous` lists them and `edges` is empty. The caller narrows with path and line through the query API. From a single symbol, direction `in` walks `calls` edges that point at it, and direction `out` walks `calls` edges that leave it. Unresolved edges are omitted. Depth 2 repeats the walk from the symbols found at depth 1 and does not loop back onto the start symbol.

`Map` builds a file graph. A resolved `calls` or `imports` edge from a symbol in file A to a symbol in file B adds an edge A to B. The edge weight is the square root of the number of such references. Personalized PageRank uses damping `0.85` for 20 iterations. Files that define a symbol whose name appears as a whole term in the query start with weight 10. Other files start at 1. The rendered map lists signature lines of symbols in the highest-ranked files until the budget is spent. A file already represented drops its lowest-ranked signatures first when the budget shrinks.

```mermaid
sequenceDiagram
  participant Query as Query API
  participant Graph
  participant Store

  Query->>Graph: Map query budget
  Graph->>Store: View symbols and edges
  Store-->>Graph: snapshot
  Graph->>Graph: file graph and PageRank
  Graph->>Graph: pack signatures into the budget
  Graph-->>Query: text
```

## Tests

- A Go fixture with one method call to a function in the same file produces an `extracted` `calls` edge. A name defined twice in that file produces an unresolved edge.
- A relative Python import `./neighbor` resolves when `neighbor.py` exists and stays unresolved when two suffixes match.
- With the grammar unavailable, the regex outline on a `.java` file records the class and does not record a call edge.
- `DeclLine` is true for `func Foo()` and false for `Foo()` inside `func Bar()`.
- `Map` with a tiny budget returns a non-empty string that stays within the budget, and a symbol named in the query outranks an unmentioned file of similar size.
