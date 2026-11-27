# Phonon

Status: approved for v1; v2 embeddings (`07-embeddings.md`) and token layer (`08-tokens.md`) in design. Slice pull requests target `dev`. `main` is production.

This repository is a new Go module, `phonon`. One resident process indexes a single worktree and answers path, content, and symbol queries. A CLI and an MCP server are front doors onto one query API. They do not keep their own indexes.

The behavior is specified here and in the component files. It is implemented in this module.

## Locked decisions

- The process stays up between queries. State for a root lives in `<root>/.phonon/` and is never walked or committed.
- The index is in memory. A versioned snapshot on disk is a startup cache. A snapshot that fails to load is discarded and the worktree is indexed again.
- The daemon listens on a Unix socket in that directory, mode `0600`. It does not open a TCP port.
- Version one speaks CLI and MCP. It has no HTTP server.
- The text index finishes before symbols. Fuzzy find works after the file list is published. Literal search works after trigrams are written. Symbol extraction runs after that, in the background, and does not block search. Embeddings run as a fourth background stage after symbols and never block search or symbol queries.
- Grammars come from a pinned release of tree-sitter-language-pack. The first index that sees a language downloads that language's parser into the user cache. Later indexes open the cached file. A failed download leaves search intact and uses the regex outline for that language.
- Embeddings use ONNX Runtime loaded dynamically via `purego` (no static `.a` CGo linking) across CPU, GPU, and NPU. `gemma2` (`EmbeddingGemma 2`) is the default; `qwen3` (`Qwen3-Embedding-0.6B`) is an install-time opt-in when hardware supports it. After install completes, `phonon setup` spawns a detached `phonon prefetch` so model weights download without waiting for the first daemon startup. Vectors persist in a content-addressed companion mmap store (`vectors.bin`) separate from `files.gob`.
- The token layer uses native BPE tokenizers to serve exact-budgeted AST-pruned TOON packs (`pack`) for frontier agents and pre-tokenized IDs or continuous latent tensors (`tokens`) for local LLMs.
- The daemon socket speaks length-prefixed JSON. The CLI and MCP tool results speak [AXI](https://axi.md/) [TOON](https://toonformat.dev/) to anything an agent reads. `--json` prints the socket object for scripts. See [design/06-query-api.md](design/06-query-api.md).
- Language servers and security scanning are outside this design. The query API stays stable so a later component can attach.
- One daemon serves one absolute root. A second worktree is a second process.

## Components

| Piece          | Spec                                             | Owns                                                        |
| -------------- | ------------------------------------------------ | ----------------------------------------------------------- |
| Indexer        | [design/01-indexer.md](design/01-indexer.md)     | Walk, ignore rules, hashes, watching, scheduling parses     |
| Store          | [design/02-store.md](design/02-store.md)         | File records, postings, symbols, edges, snapshot            |
| Fuzzy finder   | [design/03-fuzzy.md](design/03-fuzzy.md)         | Subsequence ranking of paths and symbol names               |
| Content search | [design/04-search.md](design/04-search.md)       | Trigram lookup, confirm scan, snippets                      |
| Symbol graph   | [design/05-symbols.md](design/05-symbols.md)     | Extraction, edges, token-budgeted map                       |
| Query API      | [design/06-query-api.md](design/06-query-api.md) | Operations, CLI, MCP, errors, caps                          |
| Embeddings     | [design/07-embeddings.md](design/07-embeddings.md) | Hardware runtime (CPU/GPU/NPU), `vectors.bin`, RRF ranking |
| Token layer    | [design/08-tokens.md](design/08-tokens.md)       | Native BPE, 3-tier `pack`, local LLM `ids`/`vec` export     |

See [mental-model.md](mental-model.md) for a plain-language overview of how v1 indexing connects to v2 embeddings and tokens.

Callers use the query API. The indexer is the only writer. Fuzzy find, content search, and the symbol graph only read the store, except that the indexer calls extract and trigram builders while it holds the writer role.

```mermaid
flowchart TB
  subgraph clients [Clients]
    Agent[Agent]
    Human[Human]
    LocalLLM[Local LLM Runtime]
  end

  subgraph doors [Front doors]
    CLI[CLI]
    MCP[MCP server]
  end

  subgraph engine [Engine process]
    Query[Query API]
    Fuzzy[Fuzzy finder]
    Search[Content search]
    Graph[Symbol graph]
    TokenLayer[Token layer]
    Embed[Embed engine]
    Indexer[Indexer]
    Store[Store]
  end

  Worktree[Worktree]

  Agent --> CLI
  Agent --> MCP
  Human --> CLI
  LocalLLM --> CLI
  CLI --> Query
  MCP --> Query
  Query --> Fuzzy
  Query --> Search
  Query --> Graph
  Query --> TokenLayer
  TokenLayer --> Store
  TokenLayer --> Embed
  Fuzzy --> Store
  Search --> Store
  Graph --> Store
  Embed --> Store
  Indexer --> Worktree
  Indexer --> Store
  Indexer --> Embed
```

```mermaid
classDiagram
  class QueryAPI {
    +Find(query, limit) FuzzyHits
    +Search(opts) SearchHits
    +Define(name) Symbols
    +Callers(name, direction, depth) CallResult
    +Map(query, budget) MapText
    +Pack(query, opts) PackResult
    +Tokens(query, opts) TokensResult
    +Status() Status
  }
  class Indexer {
    +Build()
    +Apply(path)
  }
  class Store {
    +Files() FileRecords
    +Postings(trigram) FileIds
    +Symbols(name) Symbols
    +Edges(id, kind) Edges
    +Swap(update)
  }
  class EmbedEngine {
    +Embed(inputs) Vectors
    +Search(vec, limit) VecHits
  }
  QueryAPI --> Store
  QueryAPI --> EmbedEngine
  Indexer --> Store
  Indexer --> EmbedEngine
```

## Startup

`find` waits until the file list is published. `search` waits until trigrams are written. `define`, `callers`, and `map` return as soon as the symbol pass has started, with `partial: true` until it finishes. Semantic `pack`, `tokens`, and `--semantic` search run against `vectors.bin` once `embedding` starts, or fall back cleanly to lexical + PageRank with `partial: true`. The wait cap is 30 seconds, then the API returns `not_ready`. Passing `partial` skips the wait and returns whatever is already published.

```mermaid
sequenceDiagram
  participant CLI
  participant Daemon
  participant Indexer
  participant Store
  participant Embed as Embed Engine
  participant Disk as Worktree

  CLI->>Daemon: connect or spawn
  Daemon->>Store: load files.gob and vectors.bin when valid
  Daemon->>Indexer: Build
  Indexer->>Disk: walk, skip ignored and symlinks
  Disk-->>Indexer: paths and sizes
  Indexer->>Store: publish file list
  Indexer->>Disk: read changed files
  Disk-->>Indexer: bytes
  Indexer->>Store: swap trigram postings
  Note over Store: search works
  Indexer->>Store: swap symbol batches
  Note over Store: define, callers, map ready
  Indexer->>Embed: embed changed AST chunks (NPU/GPU/CPU)
  Embed-->>Store: update vectors.bin
  Store-->>Daemon: phase ready
```

## Warm literal search

A literal of three or more characters does not read the whole tree. The confirm step reads only candidate files.

```mermaid
sequenceDiagram
  participant Agent
  participant MCP
  participant Query as Query API
  participant Store
  participant Search as Content search
  participant Disk as Worktree

  Agent->>MCP: search_text query limit
  MCP->>Query: Search literal
  Query->>Store: postings for each trigram
  Store-->>Query: candidate file ids
  Query->>Search: confirm and snip
  Search->>Disk: read candidates
  Disk-->>Search: bytes
  Search-->>Query: pre mid post and symbol
  Query-->>MCP: ranked hits capped
  MCP-->>Agent: TOON
```

## Packages

```
cmd/phonon
internal/daemon
internal/ignore
internal/index
internal/store
internal/fuzzy
internal/search
internal/symbols
internal/embed
internal/tokens
internal/query
internal/mcp
```

`cmd/phonon` builds the `phonon` CLI binary (`go build -o phonon ./cmd/phonon`). Subcommands are `daemon`, `find`, `search`, `define`, `callers`, `map`, `pack`, `tokens`, `status`, `setup`, `prefetch`, `config`, and `mcp`.

## Threat model

The socket is reachable by the owning user only. Requests name queries and relative paths. The daemon cleans every path and refuses `.` and `..` segments that would leave the root. Results use slash-separated paths relative to the root. The process does not bind a network port, does not run shell commands for search, and does not follow symlinks.

The only network uses are the grammar download and the embedding runtime/model prefetch. Both write into the user cache (`os.UserCacheDir()/phonon/`), verify pinned releases or SHA-256 digests before atomic rename, and load native binaries in-process (`dlopen`). The cache is trusted toolchain state. Details and the user-facing warning are in the README.

## Outside this design

- A second root inside one process.
- HTTP or a web UI.
- Native Windows support (tabled for a future slice).
- Training LLM-side soft-token projectors or adapters (external to `phonon`).
- Language servers, SCIP, and compiler-accurate references.
- Security rule packs and taint analysis.
- Edit-distance matching. A query character that is absent from the target does not match.
