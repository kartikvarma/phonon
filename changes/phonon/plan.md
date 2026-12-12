# Plan: Phonon

- **id:** phonon
- **pr_policy:** one_slice_one_pr
- **branches:** `main` is production. `dev` is active development. Each slice is one pull request into `dev`. All 14 slices are complete and merged into `dev`.
- **design:** [docs/design.md](../../docs/design.md)

All 14 slices (`find`, `search`, `symbols`, `mcp`, `agent-install`, `fast-index`, `mmap-store`, `rebrand`, `tokens-bpe`, `embed-runtime`, `vector-store`, `ort-session`, `hybrid-pack`, and `latent-export`) are merged into `dev`. `latent-export` landed in pull request #19.

A slice is demonstrable from the CLI before the next slice exists. Commits inside a slice stay around five or six files. Tests are `go test ./...`. Tree-sitter tests that would download a grammar must use a fake downloader. `go test -tags notreesitter ./...` stays on the regex outline and does not open the network.

## Slices

| Order | Slice | Pull request | Demonstrates | Depends on |
|---|---|---|---|---|
| 1 | find | into `dev` | `phonon find` and `status` | — |
| 2 | search | into `dev` | `phonon search` | find |
| 3 | symbols | into `dev` | `define`, `callers`, `map` | find |
| 4 | mcp | into `dev` | the same operations over stdio, tool text in TOON | find, search, symbols |
| 5 | agent-install | into `dev` | install-time skill or per-worktree MCP | mcp |
| 6 | fast-index | into `dev` | fast cold indexing, zero-alloc search fast-reject, `map --fields` | symbols |
| 7 | mmap-store | into `dev` | binary v2 snapshot, `unix.Mmap` postings, LSM dirty overlay | fast-index |
| 8 | rebrand | into `dev` | unified `phonon` binary, module, `.phonon/`, `PHONON_*` env vars | mmap-store |
| 9 | tokens-bpe | into `dev` | native BPE tokenizer, exact `map` budgets, `phonon pack` (3-tier TOON), `phonon tokens --format ids` | rebrand |
| 10 | embed-runtime | into `dev` | `purego` ONNX Runtime loader (CPU/GPU/NPU), `ModelSpec` (`gemma2` default + `qwen3`), `phonon setup`, detached `phonon prefetch` | rebrand |
| 11 | vector-store | into `dev` | AST chunker, `vectors.bin` mmap arena, non-blocking `embedding` phase, incremental chunk hashing | embed-runtime |
| 12 | ort-session | into `dev` | ORT session, model tokenization, and `Run` behind `OpenBackend`, pinned artifact digests; real vectors in `vectors.bin` | embed-runtime, vector-store |
| 13 | hybrid-pack | into `dev` | RRF vector + trigram + PageRank fusion in `phonon pack`, `search --semantic`, MCP `pack_context`, `VectorStore.Search` | tokens-bpe, vector-store |
| 14 | latent-export | into `dev` | `phonon tokens --format vec` FP16/INT8 soft-token tensor export (inline or shared mmap) | vector-store |

Search does not wait on symbols. The `def` column in search results becomes meaningful in the symbols slice. The on-disk snapshot grows with each slice: file records, then trigram postings, then symbols and edges.

## find

Walk one worktree, ignore files, publish the file list, rank paths, and answer `find` and `status` in TOON. The daemon, socket, and phases through the published file list land here. Trigram postings and symbol extraction do not.

| Task | Owns | File |
|---|---|---|
| t1 | `Ignore`, `Index` file list | [t1-ignore-walk.md](t1-ignore-walk.md) |
| t2 | `Store` file records and the file snapshot | [t2-file-store.md](t2-file-store.md) |
| t3 | `Fuzzy` | [t3-fuzzy.md](t3-fuzzy.md) |
| t4 | `Daemon`, `QueryFind`, `QueryStatus` | [t4-daemon-find.md](t4-daemon-find.md) |

## search

Build trigrams after the file list, confirm hits, and answer `search` in TOON. `partial` on search follows the trigram pass.

| Task | Owns | File |
|---|---|---|
| t5 | `TrigramIndex` | [t5-trigrams.md](t5-trigrams.md) |
| t6 | `Searcher`, `QuerySearch` | [t6-search.md](t6-search.md) |

## symbols

Extract names after trigrams. Download a grammar on first use of a language into the user cache. Fall back to the regex outline when a grammar is missing. Answer `define`, `callers`, and `map`.

| Task | Owns | File |
|---|---|---|
| t7 | `Extractor` regex path, symbol records | [t7-regex-outline.md](t7-regex-outline.md) |
| t8 | `GrammarCache`, tree-sitter extraction | [t8-grammars.md](t8-grammars.md) |
| t9 | `Resolver`, `QueryDefine`, `QueryCallers`, `QueryMap` | [t9-define-callers-map.md](t9-define-callers-map.md) |

## mcp

Forward the six operations over MCP stdio. The tool-result text is the same TOON the CLI prints.

| Task | Owns | File |
|---|---|---|
| t10 | `MCPServer` | [t10-mcp.md](t10-mcp.md) |

## agent-install

Ask at install time whether agents should run the CLI through a skill or call the stdio server. The skill is the recommendation. MCP is registered for one worktree.

| Task | Owns | File |
|---|---|---|
| t11 | `AgentSkill`, `AgentMCP` | [t11-agent-install.md](t11-agent-install.md) |

## fast-index

Remove quadratic bottlenecks in cold indexing, reuse file buffers across search and tree-sitter workers, guard unchanged files with nanosecond mtime, and expose optional `path,line,kind,name,sig` columns on `map`.

| Task | Owns | File |
|---|---|---|
| t12 | Flat `Trigrams`, single-pass `Store.Swap` | [t12-flat-trigrams-and-swap.md](t12-flat-trigrams-and-swap.md) |
| t13 | `ScanMeta`, `ReadAndHash`, parallel `Build`, `Mtime` guard | [t13-single-read-parallel-build.md](t13-single-read-parallel-build.md) |
| t14 | Search worker buffers, `Resolve`/`walkCalls` indexing, `Parser` pool | [t14-worker-buffers-and-pooling.md](t14-worker-buffers-and-pooling.md) |
| t15 | `MapSymbols`, `map --fields` in CLI, MCP, and skill | [t15-map-fields.md](t15-map-fields.md) |

## mmap-store

Replace gob payload serialization with a flat binary v2 arena mapped with `unix.Mmap` and keep incremental watch updates fast with an immutable copy-on-write `Bitset` and `delta` overlay compacted on `Save`.

| Task | Owns | File |
|---|---|---|
| t16 | Binary v2 codec (`PHONON\x00\x02`), `unix.Mmap` reader, delta-varint postings | [t16-binary-snapshot-mmap.md](t16-binary-snapshot-mmap.md) |
| t17 | `Bitset` + `delta` overlay, fast small-update `Store.Swap`, `Save` compaction | [t17-lsm-dirty-overlay.md](t17-lsm-dirty-overlay.md) |

## tokens-bpe

Implement `internal/tokens` with native BPE tokenization (`o200k_base`, `cl100k_base`, `tokenizer.json`), replace the 4-byte estimate in `map`, add 3-tier AST-pruned `phonon pack` TOON output, and add `phonon tokens --format ids` with KV-cache-stable deterministic ordering.

| Task | Owns | File |
|---|---|---|
| t18 | `Tokenizer`, `o200k_base`/`cl100k_base`/`tokenizer.json`, exact `map` budgets | [t18-bpe-tokenizer-and-map.md](t18-bpe-tokenizer-and-map.md) |
| t19 | `Packer`, 3-tier AST-pruned `phonon pack` TOON and `--json` | [t19-packer-and-pack-cli.md](t19-packer-and-pack-cli.md) |
| t20 | `TokenExporter`, deterministic `phonon tokens --format ids` | [t20-tokens-export-ids.md](t20-tokens-export-ids.md) |

## embed-runtime

Merged into `dev` in pull request #15. Spec: [docs/design/07-embeddings.md](../../docs/design/07-embeddings.md) sections "Model profiles", "Hardware runtime", and "Install setup & background prefetch". Chunking, `vectors.bin`, the `embedding` indexer phase, hybrid rank, and `tokens --format vec` are later slices. This slice does not call the network in tests.

Goal: a machine can select `gemma2`, `qwen3`, or `none`, dlopen ONNX Runtime with `purego` when the cache has the shared library, and download pinned artifacts after install without blocking the shell. This slice closes the library handle after `Dlopen` and does not create an ORT session or run a graph. Lexical and symbol commands keep working when the runtime or the model is missing, and when the binary is built with `-tags noembed`. `phonon setup` writes the config and spawns `phonon prefetch` only after every artifact URL and SHA-256 digest is pinned.

| Task | Owns | File |
|---|---|---|
| t21 | `ModelSpec` registry, pooling, hardware gate | [t21-model-spec.md](t21-model-spec.md) |
| t22 | `purego` ONNX `Backend`, `DeviceInfo`, `-tags noembed` | [t22-onnx-backend.md](t22-onnx-backend.md) |
| t23 | `phonon setup`, `phonon prefetch`, install hook | [t23-setup-prefetch.md](t23-setup-prefetch.md) |

Files this slice adds or edits:

| Path | Responsibility |
|---|---|
| `internal/embed/spec.go` | Profile registry, query and document text, pooling, quantization check, `Allowed` |
| `internal/embed/backend.go` | `Backend`, `DeviceInfo`, `FakeBackend` |
| `internal/embed/ort.go` | `//go:build !noembed` dynamic loader |
| `internal/embed/ort_off.go` | `//go:build noembed` loader stub |
| `internal/embed/setup.go` | Hardware probe, `config.json`, lock, progress, prefetch |
| `internal/embed/artifacts.go` | Pinned runtime and model file table used by prefetch |
| `internal/cli/cli.go` | `setup` and `prefetch` commands |
| `internal/query/query.go` | Optional status fields, omitted when zero |
| `internal/daemon/daemon.go` | Read the prefetch lock; do not start a second download |
| `install.sh` | Run `phonon setup` after the binary is installed |

Verify each task with `go test -tags notreesitter ./internal/embed`. t22 also runs `go test -tags noembed ./internal/embed`. t23 also runs `go test -tags notreesitter ./internal/cli ./internal/daemon`. No task downloads a real model.

## vector-store

Merged into `dev` in pull request #16. Spec: [docs/design/07-embeddings.md](../../docs/design/07-embeddings.md) sections "AST chunking & vectors.bin" and "Indexing phase & hybrid retrieval".

Add AST symbol chunking, content-addressed `vectors.bin` (`PHNVEC\x00\x01`) mmap store with binary/int8/fp16 payloads, model-switch invalidation, and the non-blocking `embedding` indexer phase. Tests call `FakeBackend`. `OpenBackend` still returns `session unavailable` after `Dlopen`, and artifact URL and SHA-256 pins are empty. This slice does not add an ORT session or invent those pins, so a real machine reports `Embeddings unavailable; using lexical and symbol index.` until `ort-session` lands.

| Task | Owns | File |
|---|---|---|
| t24 | `Chunker` — symbol chunks, line windows, `chunkHash` | [t24-chunker.md](t24-chunker.md) |
| t25 | `VectorStore` — `vectors.bin` codec, `unix.Mmap` load, `Lookup`, `Swap` | [t25-vectors-bin.md](t25-vectors-bin.md) |
| t26 | `embedding` daemon phase, chunk reuse, status fields | [t26-embedding-phase.md](t26-embedding-phase.md) |

Files this slice adds or edits:

| Path | Responsibility |
|---|---|
| `internal/vectors/chunk.go` | `Chunks` over one file's symbols and bytes |
| `internal/vectors/vectors.go` | `Set`, `Load`, `Save`, `Lookup`, `Swap`, fp16 and int8 encoding |
| `internal/store/store.go` | Preserve sibling files like `vectors.bin` inside `snapshot/` during `Save` |
| `internal/daemon/daemon.go` | Backend open, embedding pass, 750 ms watch coalescing, status |

`VectorStore.Search` moves to `hybrid-pack`, the first slice that reads vectors at query time. Oversized symbols split along line windows, not child AST blocks, because the symbol table does not record child blocks.

Verify t24 and t25 with `go test -tags notreesitter ./internal/vectors`. t26 runs `go test -tags notreesitter ./internal/daemon` and `go test -tags noembed ./...`. No task downloads a model.

## ort-session

Merged into `dev` in pull request #17. Spec: [docs/design/07-embeddings.md](../../docs/design/07-embeddings.md) sections "Model profiles", "Hardware runtime", and "Install setup & background prefetch".

Create the ONNX Runtime session through the `OrtApi` function table with `purego`, encode inputs with the model `tokenizer.json`, run the graph, and pool with `ModelSpec.Pool`. Pin artifact URLs and SHA-256 digests so `phonon setup` starts `phonon prefetch`.

| Task | Owns | File |
|---|---|---|
| t27 | `OrtApi` `purego` bindings and session lifecycle | [t27-ort-session.md](t27-ort-session.md) |
| t28 | Model tokenization, ONNX `Run`, and pooling | [t28-model-tokenize-run.md](t28-model-tokenize-run.md) |
| t29 | Pinned artifact digests and archive extraction | [t29-pinned-artifacts.md](t29-pinned-artifacts.md) |

Files this slice adds or edits:

| Path | Responsibility |
|---|---|
| `internal/embed/ort_api.go` | `//go:build !noembed` `OrtApi` function table `purego` bindings |
| `internal/embed/ort.go` | `OpenBackend` session creation, provider fallback, `Embed`, `Close` |
| `internal/embed/tokenize.go` | Model `tokenizer.json` BOS/EOS/pad template wrapper and batch padding |
| `internal/embed/backend.go` | Remove obsolete `runtimeBackend` placeholder; keep `Backend` & `FakeBackend` |
| `internal/embed/artifacts.go` | Pinned ONNX Runtime 1.23.2, `gemma2`, and `qwen3` URLs and SHA-256 digests |
| `internal/embed/setup.go` | Archive SHA-256 verification and ZIP extraction in `Prefetch` |
| `internal/cli/cli.go` | `prefetchArtifacts` hook for offline CLI tests |
| `internal/daemon/embed_ort_test.go` | End-to-end daemon build test using real `embed.OpenBackend` |

Verify t27 with `go test -v -race -tags notreesitter ./internal/embed` and `go test -tags noembed ./internal/embed`. Verify t28 with `go test -v -race -tags notreesitter ./internal/embed ./internal/daemon` and `go test -tags "noembed notreesitter" ./internal/embed ./internal/daemon`. Verify t29 with `go test -count=1 -race -tags notreesitter ./...` and `go test -count=1 -tags "noembed notreesitter" ./...`. No test opens the network.

## hybrid-pack

Merged into `dev` in pull request #18. Spec: [docs/design/07-embeddings.md](../../docs/design/07-embeddings.md) section "Indexing phase & hybrid retrieval" and [docs/design/08-tokens.md](../../docs/design/08-tokens.md) section "Frontier context packing".

Fuse `vectors.bin` similarity, trigram and fuzzy hits, and Personalized PageRank over `calls` and `imports` in `phonon pack`, `phonon search --semantic`, and MCP `pack_context`. Tests call `FakeBackend` or search an in-memory `vectors.Set`. This slice does not download a model. `phonon tokens --format vec` stays in `latent-export`.

| Task | Owns | File |
|---|---|---|
| t30 | `vectors.Set.Search` — int8 top pool, fp16 cosine rerank | [t30-vector-search.md](t30-vector-search.md) |
| t31 | `HybridRanker` — RRF `k = 60`, then PageRank seeds | [t31-hybrid-ranker.md](t31-hybrid-ranker.md) |
| t32 | `phonon pack`, `search --semantic`, MCP `pack_context` | [t32-hybrid-query.md](t32-hybrid-query.md) |

Files this slice adds or edits:

| Path | Responsibility |
|---|---|
| `internal/vectors/vectors.go` | `Search`: int8 coarse pool, fp16 cosine rerank |
| `internal/tokens/rank.go` | `Rank`: RRF `k = 60` and `symbols.RankFiles` seeds |
| `internal/tokens/pack.go` | Focal order comes from `Rank` |
| `internal/daemon/daemon.go` | Query embed, `Search`, semantic search |
| `internal/query/query.go` | `Request.Semantic` |
| `internal/cli/cli.go` | `search --semantic` |
| `internal/mcp/mcp.go` | `pack_context` |
| `skills/phonon/SKILL.md` | Name `pack_context` |

Verify t30 with `go test -tags notreesitter ./internal/vectors`. Verify t31 with `go test -tags notreesitter ./internal/tokens`. Verify t32 with `go test -race -tags notreesitter ./internal/tokens ./internal/daemon ./internal/cli ./internal/mcp` and `go test -tags "noembed notreesitter" ./internal/tokens ./internal/daemon ./internal/cli ./internal/mcp`. No test opens the network. t32 lands as two commits so each stays near six files.

## latent-export

Merged into `dev` in pull request #19. Spec: [docs/design/08-tokens.md](../../docs/design/08-tokens.md) section "Local LLM token & latent export (`phonon tokens`)".

Add `phonon tokens --format vec` to serve `[N, D]` `fp16` (default) or `int8` soft-token embedding tensors from `vectors.bin` over the Unix socket inline (when the serialized response fits within `4 MiB`) or via read-only `0600` atomic temp files under `<root>/.phonon/tmp/` for zero-copy `mmap`, with TTL, startup, and shutdown cleanup.

| Task | Owns | File |
|---|---|---|
| t33 | `vectors.Set.Dims`, `Records`, `Gather` | [t33-vector-gather.md](t33-vector-gather.md) |
| t34 | `TokenExporter` `--format vec` selection & tensor assembly | [t34-token-exporter-vec.md](t34-token-exporter-vec.md) |
| t35 | Wire schema, TOON format, `.phonon/tmp/` spillover & CLI tests | [t35-latent-wire-and-tmp.md](t35-latent-wire-and-tmp.md) |

Files this slice adds or edits:

| Path | Responsibility |
|---|---|
| `internal/vectors/vectors.go` | `Dims`, `Records`, `Gather` raw `fp16`/`int8` + `scales` |
| `internal/tokens/export.go` | `--format vec` RRF + PageRank 3-tier selection and `[N, D]` gather |
| `internal/query/query.go` | `MaxFrame`, `TokensResult` latent fields, TOON `FormatTokens` `vec` view |
| `internal/daemon/vectmp.go` | `<root>/.phonon/tmp/` symlink-safe `0600` spillover + TTL/shutdown cleanup |
| `internal/daemon/daemon.go` | `exportTokens` `--format vec` dispatch, `Serve` tmp lifecycle |
| `internal/cli/cli_test.go` | `phonon tokens --format vec` CLI TOON/JSON/error checks |

Verify t33 with `go test -count=1 -race -tags notreesitter ./internal/vectors`. Verify t34 with `go test -count=1 -race -tags notreesitter ./internal/tokens`. Verify t35 with `go test -count=1 -race -tags notreesitter ./...` and `go test -count=1 -tags "noembed notreesitter" ./...`. No test opens the network.
