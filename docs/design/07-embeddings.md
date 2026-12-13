# Embeddings

The embedding layer turns AST symbols into dense vectors on local silicon (NPU, GPU, or CPU), persists them in a content-addressed memory-mapped store, and fuses semantic similarity with lexical trigrams and call-graph PageRank. It runs after symbol extraction and never blocks path, content, or symbol queries.

Related: [indexer](01-indexer.md), [store](02-store.md), [symbol graph](05-symbols.md), [query API](06-query-api.md), [token layer](08-tokens.md), [mental model](../mental-model.md).

## Contract

```mermaid
classDiagram
  class ModelSpec {
    +id string
    +quantization string
    +pooling string
    +queryPrefix string
    +docTemplate string
    +nativeDims int
    +defaultDims int
    +maxTokens int
    +minRAMGB int
    +requiresAccel bool
  }
  class Backend {
    +Info() DeviceInfo
    +Embed(ctx, inputs) vectors
    +Close() error
  }
  class DeviceInfo {
    +provider string
    +accelerator string
    +modelId string
    +dims int
    +maxTokens int
  }
  class Chunker {
    +Chunk(view, file, bytes) Chunk
  }
  class VectorStore {
    +Load(dir, modelHash, dims) bool
    +Save(dir) error
    +Lookup(chunkHash) vec
    +Search(queryVec, limit) VecHit
    +Swap(update)
  }
  class HybridRanker {
    +Rank(view, vecHits, lexHits, query) RankedFile
  }
  Backend --> DeviceInfo
  Backend --> ModelSpec
  VectorStore --> Chunker
  HybridRanker --> VectorStore
```

## Model profiles

Models are declared in a static `ModelSpec` registry rather than hardcoded branches:

| Profile | Model | Quantization | Pooling | Query prefix | Document format | Native → Default dims | Token cap | Hardware gate |
|---|---|---|---|---|---|---|---|---|
| `gemma2` *(default)* | EmbeddingGemma 2 (270M text+code backbone; vision/audio unloaded) | `q8` (~280 MB) or `q4` (~150 MB); never `fp16` | Mask-aware mean pooling | `task: code retrieval \| query: ` | `title: <path>:<symbol> \| text: <code>` | `768` → `256` (L2 re-normalized) | `2048` | Any machine (≥ 4 GB RAM; CPU, GPU, or NPU) |
| `qwen3` *(opt-in)* | Qwen3-Embedding-0.6B (~596M) | `q8` (~600 MB) | Last-token pooling | `Instruct: Given a code search query, retrieve relevant code snippets and symbols that answer the query\nQuery: ` | Raw chunk text | `1024` → `256` (or `512`, L2 re-normalized) | `2048` (configurable up to `4096`) | Accelerator detected + ≥ 16 GB RAM |
| `none` | Disabled | — | — | — | — | — | — | Explicit lexical + AST only |

Matryoshka truncation slices the raw pooled vector to `dims` (`256` default) and re-normalizes with L2 before quantization or cosine comparison. `gemma2` rejects `fp16` weights because internal Gemma activations overflow in half precision.

Machine default config lives at `os.UserConfigDir()/phonon/config.json`:

```json
{"model": "gemma2", "dims": 256, "accelerator": "auto"}
```

`PHONON_MODEL` overrides the configured model per command or daemon invocation.

## Hardware runtime (CPU / GPU / NPU)

Inference loads ONNX Runtime dynamically via `purego` (`dlopen`) from `os.UserCacheDir()/phonon/runtime/<ort-version>/libonnxruntime.{dylib,so}` with zero static `.a` CGo linking. Building with `-tags noembed` omits the runtime loader and leaves lexical and AST commands intact.

At daemon boot, the backend probes execution providers (EPs) in descending order and records the selected `provider` and `accelerator`:

- **macOS (Apple Silicon):** `CoreML EP` (Apple Neural Engine NPU + Metal GPU) → `CPU EP`
- **macOS (Intel):** `CPU EP`
- **Linux:** `CUDA EP` → `MIGraphX EP` (AMD ROCm, pinned `onnxruntime_migraphx` wheel) → `OpenVINO EP` (Intel NPU / iGPU) → `CPU EP`

*(Native Windows — DirectML, QNN, OpenVINO, `install.ps1` — is deferred to a future slice.)*

If an accelerator EP fails session initialization or rejects a subgraph operator, the backend falls back to `CPU EP`, logs a single line to `<root>/.phonon/daemon.log`, and continues without restarting the daemon.

`phonon status --json` exposes optional telemetry fields omitted when zero: `filesEmbedded`, `chunksEmbedded`, `embedMs`, `accelerator`, `provider`, and `model`.

## Install setup & background prefetch

Model and runtime download begins immediately after installation finishes without blocking the user's shell or waiting for the first daemon startup.

```mermaid
sequenceDiagram
  participant User
  participant Installer as install.sh
  participant Setup as phonon setup
  participant Config as config.json
  participant Prefetch as phonon prefetch
  participant Cache as UserCacheDir/phonon
  participant Daemon

  Installer->>Setup: run after building phonon
  Setup->>Setup: probe RAM and NPU/GPU/CPU
  Setup->>User: prompt model choice (/dev/tty) or read PHONON_MODEL
  User-->>Setup: gemma2 or qwen3 or none
  Setup->>Config: write model selection
  Setup->>Prefetch: spawn detached session (phonon prefetch --model <id>)
  Setup-->>Installer: return immediately
  Prefetch->>Cache: acquire <id>.lock
  Prefetch->>Cache: download to .tmp, verify SHA-256, atomic rename
  opt daemon starts before prefetch finishes
    Daemon->>Cache: observe active <id>.lock
    Daemon-->>User: status message Downloading <model> (<pct>%)
    Prefetch-->>Daemon: lock released, files verified
    Daemon->>Daemon: load runtime + model and start embedding
  end
```

1. `install.sh` builds `phonon` and runs `phonon setup`.
2. `phonon setup` probes total system RAM and hardware accelerators:
   - When an accelerator and ≥ 16 GB RAM are present, the prompt offers `1) gemma2 (default)`, `2) qwen3 (recommended on this hardware for higher code accuracy)`, and `3) none`.
   - Below that threshold, `qwen3` is marked `(not recommended for this hardware)`.
   - Without a terminal, `PHONON_MODEL=gemma2|qwen3|none` makes the same choice; if unset, it defaults to `gemma2` without blocking.
3. Unless `none` is chosen, `phonon setup` spawns `phonon prefetch --model <id>` in a detached session (`Setsid: true`) and returns exit `0` immediately.
4. `phonon prefetch` writes `<UserCacheDir>/phonon/models/<id>.lock` and updates `<id>.progress` while streaming into `.tmp` files. Every artifact (ONNX Runtime shared library, model `.onnx` / `.onnx_data`, `tokenizer.json`) is verified against pinned SHA-256 digests before atomic rename.
5. When a daemon starts while `.lock` is held by a live PID, it does not start a second download; `status.message` reports `Search ready. Downloading <model> (<pct>%).` until the lock clears, while `find`, `search`, `define`, `callers`, and `map` remain live.

## AST chunking & vectors.bin

Chunking consumes the symbol table from [symbol graph](05-symbols.md):

- Every declaration symbol (`func`, `method`, `class`, `struct`, `interface`) with `SpanKnown == true` forms one semantic chunk bounded by `[StartLine, EndLine]`.
- Symbols exceeding the model's `maxTokens` split along child AST blocks (or line windows when flat) with a 32-token overlap.
- Files without `SpanKnown` symbols (regex outlines or prose/config files) fall back to fixed 128-line windows with 16-line overlap.
- Each chunk is hashed by `chunkHash = sha256(modelID || "\x00" || formattedChunkText)`.

Vectors live in a companion file `<root>/.phonon/snapshot/vectors.bin`, separate from `files.gob` so 2-second LSM compactions on `files.gob` do not rewrite embeddings.

`vectors.bin` uses a flat little-endian binary format mapped read-only via `unix.Mmap`:

| Section | Contents |
|---|---|
| Header (64 bytes) | Magic `PHNVEC\x00\x01`, version `1`, `modelIDHash` (32 bytes), `dims` (`uint32`), `chunkCount` (`uint32`), section offsets, `totalSize` |
| Chunk table | Fixed-stride records: `chunkHash` (32 bytes), `fileID` (`uint32`), `symbolID` (`uint64`), `startLine` (`uint32`), `endLine` (`uint32`), `tokenCount` (`uint32`), `flags` (`uint32`) |
| Binary codes | Packed `dims / 8` bytes per chunk (1-bit sign sketch for coarse Hamming prefilter) |
| Int8 quantized vectors | `dims` `int8` values + `float32` scale per chunk for fast dot-product scan |
| FP16 vectors | `dims` `uint16` IEEE-754 half-precision components for exact top-K cosine rerank and latent export |

On `Load`, `vectors.bin` is discarded if its magic, size, `modelIDHash`, or `dims` disagree with the active `ModelSpec`. Switching from `gemma2` to `qwen3` cleanly invalidates the old file and rebuilds vectors in the background without mixing vector spaces.

During incremental indexing, unchanged chunks whose `chunkHash` already exists in the prior `vectors.bin` are copied without calling the embedding backend; editing one function re-embeds only that function.

## Indexing phase & hybrid retrieval

The daemon adds `embedding` as a non-blocking 4th phase after `symbols`:

| Phase | `status.message` | Queryable |
|---|---|---|
| `walking` | `Indexing filenames.` | Nothing yet |
| `indexing` | `Text index {filesIndexed}/{filesListed}. Search is partial.` | `find` |
| `symbols` | `Search ready. Symbols {filesSymbolled}/{filesToSymbol}.` | `find`, `search` |
| `embedding` | `Symbols ready. Embeddings {chunksEmbedded}/{chunksTotal}.` | `find`, `search`, `define`, `callers`, `map`; semantic queries set `partial: true` |
| `ready` | `Index ready.` | All operations complete |

File watcher events continue to trigger trigrams and symbols at 100 ms; embedding work coalesces over a wider 750 ms window with bounded batch sizes (e.g., 16 chunks per NPU/GPU call) to keep interactive latency low and prevent thermal spikes.

Hybrid retrieval runs three signals:

1. **Coarse-to-fine vector search:** Scan `vectors.bin` `int8` / binary codes for top-`K` (`K = 128`) candidates, rerank with `fp16` cosine similarity against the prefixed query vector.
2. **Lexical signal:** Existing trigram literal/identifier hits and fuzzy symbol matches.
3. **Reciprocal Rank Fusion (RRF) + PageRank:** Fuse vector and lexical ranks via RRF (`k = 60`), then seed Personalized PageRank ([symbol graph](05-symbols.md#L118)) over resolved `calls` and `imports` edges to surface focal symbols together with their callers and callees.

## Failure behavior & security

- Runtime shared libraries and model files are downloaded only from pinned URLs and verified by SHA-256 before entering the cache.
- Offline startup, missing runtime/model, `-tags noembed`, or an unrecoverable inference error never breaks lexical search or AST navigation: the daemon sets phase `ready`, appends `Embeddings unavailable; using lexical and symbol index.` to `status.message`, and serves `pack` / semantic queries via lexical + PageRank fallback with `partial: true`.

## Tests

- A `FakeBackend` returns deterministic normalized vectors without loading ONNX Runtime or opening the network.
- `gemma2` applies mask-aware mean pooling, prepends `task: code retrieval | query: `, truncates `768 -> 256`, L2 re-normalizes, and rejects `fp16`.
- `qwen3` applies last-token pooling, prepends its `Instruct:` query prefix, leaves document chunks unprefixed, and is gated behind accelerator + ≥ 16 GB RAM in `SetupDecision`.
- `vectors.bin` round-trips across `Save` / `Load` (`unix.Mmap`), reuses unchanged `chunkHash` entries on single-function edits, and invalidates cleanly when `modelID` changes.
- `phonon prefetch` writes `.lock` and `.progress`, verifies SHA-256 via a fake HTTP server, and a concurrent daemon observes the lock without starting a duplicate download.
- `-tags noembed` builds and passes `go test -tags noembed ./...` with zero runtime dependencies.
