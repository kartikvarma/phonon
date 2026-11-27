# Token layer

The token layer replaces byte-length approximations with native BPE tokenization and serves two distinct LLM consumers from one resident index: exact-budgeted, AST-pruned TOON packs for frontier text APIs (`phonon pack` / MCP `pack_context`), and pre-tokenized or continuous latent outputs for local open-weight LLMs (`phonon tokens`).

Related: [symbol graph](05-symbols.md), [query API](06-query-api.md), [embeddings](07-embeddings.md), [mental model](../mental-model.md).

## Contract

```mermaid
classDiagram
  class Tokenizer {
    +Encoding() string
    +Count(text) int
    +Encode(text) uint32
    +Decode(ids) string
  }
  class Packer {
    +Pack(view, vectors, query, opts) PackResult
  }
  class TokenExporter {
    +Export(view, vectors, query, opts) TokensResult
  }
  class PackResult {
    +tokensUsed int
    +budget int
    +tokenizer string
    +tier1 Count
    +tier2 Count
    +tier3 Count
    +partial bool
    +toon string
  }
  class TokensResult {
    +format string
    +tokenizer string
    +ids uint32
    +spans TokenSpan
    +tensorPath string
    +shape uint32
    +dtype string
  }
  Packer --> Tokenizer
  TokenExporter --> Tokenizer
  Packer --> PackResult
  TokenExporter --> TokensResult
```

## Native tokenizers

`internal/tokens` embeds or loads fast BPE vocabularies (`o200k_base` default, `cl100k_base`, and the active embedding model's `tokenizer.json`):

- `map --tokens N` uses the selected native tokenizer instead of the `4 bytes = 1 token` estimate in [symbol graph](05-symbols.md#L32).
- `TokenCount` for each AST chunk is cached inside `vectors.bin` when embeddings are built so `pack` budgets do not re-tokenize unchanged symbols on every query.
- Tokenization never invokes external Python scripts or network calls (`o200k_base` / `cl100k_base` tables are compiled or cached locally).

## Frontier context packing (`phonon pack` / `pack_context`)

Frontier LLMs (Claude, GPT, Gemini) accept UTF-8 text only. `phonon pack` eliminates raw-file bloat by packing the highest-value hybrid + PageRank results into an exact `--tokens N` budget (default `2048`, cap `32768`) across three progressive fidelity tiers:

| Tier | Selection | Rendering |
|---|---|---|
| **Tier 1 (Focal)** | Top RRF + PageRank symbols (`--focal`, default up to 60% of budget) | Full or AST-pruned source body (`path`, `line`, `kind`, `name`, `code`), optionally stripping comments/redundant blank lines (`--prune`) |
| **Tier 2 (1-hop neighbors)** | Direct callers, callees, and imported types of Tier 1 symbols (up to 30% of budget) | Exact declaration signatures (`path`, `line`, `kind`, `sig`) — no bodies |
| **Tier 3 (Peripheral)** | Remaining high-PageRank files and symbols (remaining budget) | Compact path + symbol summary lines |

When embeddings are still building (`phase == "embedding"`) or unavailable (`none` / `-tags noembed`), `pack` runs cleanly on lexical + PageRank seeds and sets `partial: true` with the active `status.message`.

Example TOON output:

```text
phase: ready
message: Index ready.
partial: false
tokenizer: o200k_base
tokens: 1842/2048
tier1: 3
tier2: 8
tier3: 5
focal[3]{path,line,kind,name,tokens,code}:
  internal/store/mmap.go,56,func,openMmapBase,412,"func openMmapBase(path string, expectedHash []byte) (*MmapBase, error) { ... }"
neighbors[8]{path,line,kind,sig}:
  internal/store/mmap.go,94,func,func parseHeaderAndValidate(data []byte) (*MmapBase, error)
  internal/store/store.go,210,method,func (s *Store) Load(dir string) bool
peripheral[5]{path,symbols}:
  internal/store/codec.go,writeBinaryPayload;encodePostings
help[1]:
  Run `phonon callers <name>`
```

## Local LLM token & latent export (`phonon tokens`)

Local runtimes (`llama.cpp`, `MLX`, `vLLM`, custom adapters) can bypass text formatting and consume tokenized IDs or continuous embeddings directly over the Unix socket or a read-only shared `mmap` region.

```mermaid
sequenceDiagram
  participant Runtime as Local LLM Runtime
  participant CLI as phonon tokens / Socket
  participant Store as Snapshot + vectors.bin
  participant Tok as Tokenizer

  Runtime->>CLI: tokens query --format ids|vec --budget 2048
  CLI->>Store: hybrid RRF + PageRank selection
  alt --format ids
    CLI->>Tok: fetch or encode BPE uint32 IDs
    CLI->>CLI: sort chunks deterministically by (tier, chunkHash)
    CLI-->>Runtime: []uint32 token IDs + chunk span offsets
  else --format vec
    CLI->>Store: gather [N, D] fp16/int8 vectors from vectors.bin
    alt payload <= 4 MiB
      CLI-->>Runtime: inline tensor + symbol metadata JSON/binary
    else payload > 4 MiB
      CLI->>CLI: write read-only file under <root>/.phonon/tmp/
      CLI-->>Runtime: tensorPath + shape + dtype + spans
    end
  end
```

### Formats

1. **`--format ids` (Plug-and-play for `llama.cpp` / `vLLM` / `MLX`):**
   - Emits `[]uint32` BPE token IDs (matching `--tokenizer`, e.g. `o200k_base`, `cl100k_base`, or a local `tokenizer.json` path) plus a `spans` table (`symbolID`, `path`, `startToken`, `endToken`, `chunkHash`).
   - **KV-cache prefix stability:** Within each tier, chunks are ordered deterministically by `(tier, chunkHash)` rather than volatile floating-point score jitter. Unchanged prefixes keep identical token sequences across turns so the local inference engine reuses its KV cache without re-prefill.
2. **`--format vec` (Continuous soft tokens for projector-enabled LLMs):**
   - Emits `[N, D]` `fp16` (default) or `int8` embedding vectors straight from `vectors.bin` alongside chunk metadata (`symbolID`, `path`, `startLine`, `endLine`, `chunkHash`).
   - Inline payloads fit inside the 4 MiB socket frame; larger tensors write to a temporary read-only `0600` file under `<root>/.phonon/tmp/` and return `tensorPath` for zero-copy `mmap` by the local runtime.
   - **Model-space boundary:** Embedding vectors (`gemma2` / `qwen3`) live in the retriever's space, not a decoder LLM's native hidden space. Feeding `--format vec` directly into a decoder requires an external LLM-side modality projector or adapter (e.g., `xRAG` / `COCOM`); training and hosting that projector is outside `phonon`.
3. **`--format vq` (Reserved Phase 2):**
   - Reserved for Residual Vector Quantization (RVQ) discrete codebook token IDs (`[c1..cM]` per chunk) once discrete codebook training is added.

## CLI & MCP extensions

CLI subcommands added to [query API](06-query-api.md):

```text
phonon pack QUERY [--root PATH] [--tokens N] [--tokenizer NAME] [--prune] [--fields LIST] [--json]
phonon tokens QUERY [--root PATH] [--format ids|vec] [--dtype fp16|int8] [--tokens N] [--tokenizer NAME|PATH] [--json]
phonon search QUERY [--semantic] ...
phonon setup [--model gemma2|qwen3|none] [--yes]
phonon prefetch [--model gemma2|qwen3]
phonon config [get|set KEY VALUE]
```

MCP exposes `pack_context` (the `pack` operation) returning the same TOON payload as `phonon pack`, preserving single-text-block agent ergonomics. `tokens` stays CLI / socket-only so frontier MCP hosts do not receive raw binary token arrays.

## Tests

- `Tokenizer.Encode` / `Decode` round-trips UTF-8 Go, Python, and TypeScript fixtures identically to `o200k_base` reference vectors.
- `Pack` never exceeds `--tokens N` as measured by the active `Tokenizer`, drops Tier 3 then Tier 2 before truncating Tier 1, and falls back to lexical + PageRank with `partial: true` when `vectors.bin` is absent.
- `phonon tokens --format ids` produces byte-identical prefix token arrays across repeated queries when underlying symbols are unchanged (KV-cache prefix determinism).
- `phonon tokens --format vec` returns exact `[N, D]` shapes matching `vectors.bin` dimensions and cleans up `<root>/.phonon/tmp/` tensor files on TTL or daemon shutdown.
