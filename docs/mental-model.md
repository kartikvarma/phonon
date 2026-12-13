# Phonon: Embedding & Token Layer Mental Model

### 1. How is the index stored right now?

Today, `phonon` keeps the live index **in RAM** inside the background daemon, and saves a cache on disk inside your repo at **`<repo>/.phonon/snapshot/`** ([docs/design/02-store.md](design/02-store.md)):

* **`manifest.gob`** — A tiny header file with the version number (`1`), index phase (`ready`), and a SHA-256 checksum so corrupt snapshots are safely discarded and rebuilt.
* **`files.gob`** — A single flat binary file (magic header `PHONON\x00\x02`) containing 4 packed tables:
  1. **Files** (paths, sizes, hashes, mtimes)
  2. **Trigrams & Postings** (every 3-letter sequence → list of file IDs that contain it)
  3. **Symbols** (every function/class/struct name, signature, and line range)
  4. **Edges** (which function calls which, and which file imports which)

**How it stays fast:** When the daemon starts, it uses **`mmap`** (memory mapping) to attach `files.gob` directly without copying everything into Go heap memory. When you edit a file, `phonon` doesn't rewrite the whole file right away—it marks the old file ID as deleted in a tiny bitset and writes just the changed file into an in-memory **delta overlay**, then compacts it cleanly back to disk in the background (at most once every 2 seconds).

---

### 2. When does the vector store get created, and where does it live?

**When:** It runs as a **4th background stage** *after* symbols finish:

```text
1. Walk files      (~5 ms)   --> `phonon find` works immediately
2. Build trigrams  (~50 ms)  --> `phonon search` works immediately
3. Extract symbols (~300 ms) --> `phonon define`, `callers`, `map` work immediately
4. Build vectors   (async)   --> `phonon pack` / semantic search / `tokens` unlock progressively
```

Because it runs last and in the background, you **never wait** on embeddings to search or navigate code. When you edit a file later, `phonon` hashes each function individually and **only re-embeds the exact function(s) you changed** (debounced ~0.5–1 second so typing doesn't hammer your GPU/NPU).

**Where it lives (two separate places, just like grammars today):**
1. **Per-repo vector index:** `<repo>/.phonon/snapshot/vectors.bin` (right next to `files.gob`, gitignored). Keeping it in a *separate* file from `files.gob` is intentional: editing 1 line won't force `phonon` to rewrite tens of megabytes of vectors every 2 seconds.
2. **Shared model & runtime cache (downloaded once for your whole machine):**
   * `~/Library/Caches/phonon/runtime/` — ONNX Runtime library (`libonnxruntime.dylib`)
   * `~/Library/Caches/phonon/models/<model-name>/` — the model weights & tokenizer

---

### 3. What lightweight embedding models exist—and are Gemma models available?

**Yes! Google's Gemma family actually has some of the best edge/local embedding models available right now:**

| Model | Size (Params) | Disk / RAM (Quantized Q4/Q8) | Max Context | Output Dims (Matryoshka) | Why It Fits `phonon` |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **EmbeddingGemma 2** *(text+code backbone)* | **270M** *(modular; vision/audio stay unloaded)* | ~150–280 MB | **8,192 tokens** | 768 → **256 / 128** | **Top pick.** Huge 8K context fits almost any function in one shot, built for code + text, ONNX available (`onnx-community/embeddinggemma-2-ONNX`). |
| **EmbeddingGemma (v1)** | **308M** | ~180–300 MB | 2,048 tokens | 768 → **256 / 128** | Battle-tested on-device ONNX model (`q8`/`q4`; avoid `fp16` on Gemma v1 due to activation overflow). |
| **Snowflake Arctic Embed XS / BGE-small** | **22M–33M** | ~25–45 MB | 512 tokens | 384 | Ultra-fast CPU-only fallback for low-power machines, though weaker on long code functions. |
| **Qwen3-Embedding-0.6B / Nomic-Embed-Code** | **600M** | ~350–600 MB | 8K–32K | 1024 → 256/512 | High-accuracy opt-in profile if you want maximum code retrieval quality on GPU/NPU. |

**What "Matryoshka" means in plain English:** Just like Russian nesting dolls, the model packs the *most important meaning* into the first 128–256 numbers of its 768-number vector. That lets `phonon` chop off the tail (`768 → 256` dims), cutting disk and RAM usage by **3×–6×** with almost zero drop in search quality.

---

### 4. How is supporting Frontier Models different from Local / Open-Weight Models?

Think of it like talking to a **locked black box over the phone** vs. **plugging directly into a brain**:

| Aspect | Frontier Models (Claude, GPT, Gemini via API/MCP) | Local / Open-Weight Models (`llama.cpp`, `MLX`, `vLLM`) |
| :--- | :--- | :--- |
| **What input they accept** | **UTF-8 text only.** You *cannot* send them raw embedding vectors or pre-computed token IDs—they reject anything other than text prompts. | **Text, raw BPE Token IDs (`[128000, 412, ...]`), or continuous embedding vectors** (with a small projector adapter). |
| **What "tokens instead of text" means here** | **Extreme context compression:** Use local NPU embeddings + call graph to pick *only* the right functions, strip noise/bodies of secondary neighbors, count exact BPE tokens, and send a dense ~1,500-token TOON/AST pack instead of 15,000 tokens of raw files. | **Two real levels beyond text:**<br>1. **Today (plug-and-play):** Send pre-tokenized **Token IDs** sorted deterministically so the local LLM skips tokenization *and* reuses its **KV-cache** across turns.<br>2. **Advanced (with projector):** Send **soft-token embedding vectors** directly into the LLM's first layer—representing a whole 300-token function as **1–4 continuous vectors** instead of 300 text tokens. |
| **Effort to wire up** | Works immediately with Claude Code, Codex, Copilot, OpenCode via CLI/MCP. | Level 1 (`ids`) works immediately with stock `llama.cpp`/`vLLM`/`MLX`. Level 2 (`vec` soft tokens) requires a small trained **bridge/projector** matched to that specific local LLM. |

> **Important honesty check:** You *cannot* feed EmbeddingGemma's vectors directly into a stock Llama or Qwen model and expect it to understand them out of the box—their vector spaces are different languages. To make a local LLM "read" embeddings directly as soft tokens, you need a tiny trained translator layer (an MLP projector or LoRA, see Question 6). Pre-tokenized BPE IDs + KV-cache-stable packing, however, work on day 1 with zero training!

---

### 5. What complexity, time, and storage will this add?

#### Engineering Complexity (honest view)
* **Low–Medium:** BPE tokenizer + `phonon pack` (pure Go/minimal deps, easy to test).
* **Medium:** Loading ONNX Runtime dynamically via `purego` across macOS (CoreML/ANE), Linux (CUDA/CPU), and Windows (DirectML/QNN)—mainly packaging, runtime version pinning, and graceful fallback when a GPU/NPU driver refuses an op.
* **High (only for Level 2 soft tokens):** Training/distributing a projector adapter per local LLM family so the LLM understands `phonon`'s embedding vectors natively. (Which is why we keep that as an optional final slice!)

#### Storage Footprint (assuming EmbeddingGemma 2 truncated to 256 dims, FP16 + INT8 + hash ≈ ~600 bytes/symbol)

| Repo Size | Approx. Symbols / Chunks | `vectors.bin` Size (per repo) | Shared Machine Cache (one-time) |
| :--- | :--- | :--- | :--- |
| **Small** (e.g., `phonon`, ~50 files) | ~500 chunks | **~300 KB** | ~200–350 MB (runtime + quantized model) |
| **Medium** (~2,000 files) | ~20,000 chunks | **~12 MB** | *(same shared cache)* |
| **Large Monorepo** (~20,000 files) | ~200,000 chunks | **~120 MB** | *(same shared cache)* |

#### Indexing & Query Time (approximate, ~150 tokens avg per function)

| Hardware | Cold Build (500 chunks) | Cold Build (20k chunks) | 1 Edited Function | Single Query Latency |
| :--- | :--- | :--- | :--- | :--- |
| **Apple Silicon NPU/GPU (CoreML) or CUDA GPU** | **1–2 sec** | **25–90 sec** *(background)* | **5–20 ms** | **5–15 ms** |
| **CPU only (x86/ARM)** | **10–25 sec** | **5–15 min** *(background)* | **30–80 ms** | **15–40 ms** |

*(Remember: because `vectors.bin` is keyed by function content hash, cold builds only happen **once**; restarts and branch switches load in milliseconds via `mmap`.)*

---

### 6. Research Papers Doing This Exact Thing

Yes—passing compressed embeddings / soft tokens instead of raw text to LLMs is an active, well-studied area! The 5 foundational papers to read:

1. **xRAG** — *"xRAG: Extreme Context Compression for Retrieval-augmented Generation with One Token"* (Cheng et al., NeurIPS 2024)
   * **Closest to your idea:** Takes pre-computed document embeddings directly from a retriever (just like `phonon`'s `vectors.bin`!) and maps each chunk through a lightweight **modality projector** into **a single soft token** for a frozen LLM.
2. **COCOM** — *"Context Embeddings for Efficient Answer Generation in RAG"* (Rau et al., 2024/2025)
   * Compresses retrieved chunks into a small set of context embeddings (e.g., 4–16 soft tokens per chunk) and fine-tunes the LLM decoder with LoRA to reason across multiple compressed chunks simultaneously.
3. **ICAE** — *"In-Context Autoencoder for Context Compression in a Large Language Model"* (Ge et al., ICLR 2024)
   * Compresses long context windows into compact dense "memory slots" (4×–8× compression) that the LLM attends to directly instead of re-reading raw text tokens.
4. **CEPE** — *"Long-Context Language Modeling with Parallel Context Encoding"* (Yen et al., ACL 2024)
   * Uses a small parallel encoder to encode retrieved chunks independently and injects their representations into a decoder LLM via lightweight cross-attention layers.
5. **LLMLingua / LongLLMLingua** (Jiang et al., Microsoft, EMNLP 2023 / ACL 2024)
   * The **frontier-model (hard-prompt)** counterpart: uses a tiny local model to score and prune low-information text tokens before sending the compressed prompt to closed frontier APIs like Claude or GPT.

---

### Putting It Together: The Simple Mental Model

If we strip away all the jargon, the whole flow is just:
1. **`phonon` already reads your code and splits it into functions** (`files.gob`).
2. **In the background, a tiny local model (like EmbeddingGemma 2, ~200 MB) reads each function on your NPU/GPU/CPU** and saves a compact fingerprint vector in `vectors.bin`.
3. **When an agent asks a question:**
   * If it's a **Frontier Agent (Claude/Codex/Gemini)** → `phonon` finds the exact right functions + callers and sends a razor-thin, exact-token-budgeted summary instead of whole files.
   * If it's a **Local LLM** → `phonon` can hand over **pre-tokenized Token IDs** immediately (skipping text + keeping KV-cache warm), and later **soft-token vectors** (`xRAG`-style) if paired with a projector.
