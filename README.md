# phonon

A resident Go process that indexes one worktree and answers path, content, and symbol queries through a CLI and an MCP server.

Named after the *phonon* — a quantum of vibration carrying energy through a crystal lattice — reflecting a resident engine that senses file changes and propagates signals across a codebase's symbol graph.

The approved design is in [docs/design.md](docs/design.md). Component specs:

- [Indexer](docs/design/01-indexer.md)
- [Store](docs/design/02-store.md)
- [Fuzzy finder](docs/design/03-fuzzy.md)
- [Content search](docs/design/04-search.md)
- [Symbol graph](docs/design/05-symbols.md)
- [Query API](docs/design/06-query-api.md)
- [Embeddings](docs/design/07-embeddings.md)
- [Tokens](docs/design/08-tokens.md)

This repository reimplements that behavior. It does not import or copy the px0 source tree.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/kartikvarma/phonon/main/install.sh | bash
```

By default, `install.sh` downloads the SHA-256-verified prebuilt release archive for Linux or macOS (`amd64` / `arm64`) into `~/.local/bin/phonon` — requiring no Go, Git, or C compiler.

If no prebuilt release is available yet for your platform, or if `PHONON_FROM_SOURCE=1`, `PHONON_REF`, or `PHONON_TAGS` is set, the script clones the repository (`dev` by default; `PHONON_REF=main` for `main`) and builds with Go `1.26.12+` (Go 1.26+ with `GOTOOLCHAIN=auto`). A C compiler (`cc`, `gcc`, or `clang`) enables the native tree-sitter path; without one, or with `PHONON_TAGS=notreesitter`, symbols fall back to the line outline. Add `noembed` (e.g. `PHONON_TAGS=noembed`) to omit the embedding runtime entirely.

Environment overrides:

- `BINDIR` — install directory (default: `~/.local/bin`)
- `PHONON_VERSION` — install a specific GitHub release tag (e.g. `v0.1.0`)
- `PHONON_FROM_SOURCE=1` — build from git source instead of downloading a release
- `PHONON_REF` — git branch or tag to build from source (implies source build; default: `dev`)
- `PHONON_TAGS` — build tags such as `notreesitter` or `noembed` (implies source build)
- `PHONON_MODEL` — model choice for non-interactive setup (`gemma2`, `qwen3`, or `none`)

After installing the binary, `install.sh` runs `phonon setup` (unless built with `noembed`), which saves the machine config and starts `phonon prefetch` in the background to cache the pinned ONNX Runtime libraries and embedding model weights.

It then asks how agents should use the engine. The recommended answer is a skill, which tells the agent to run `phonon` in the current worktree. The other answer is MCP, which registers `phonon mcp --root` for one worktree. The question is read from the terminal, because `curl | bash` has already taken standard input. Without a terminal, set `PHONON_AGENT` to `skill`, `mcp`, `both`, or `skip`. `PHONON_HOSTS` picks from `claude`, `codex`, `pi`, `opencode`, `grok`, and `copilot` (Copilot CLI is the GitHub agent). `PHONON_ROOT` is the MCP worktree and defaults to the current directory.

The skill is copied to `~/.agents/skills/phonon/`. Claude Code, Codex, and Pi also get a link in their own skill directory. OpenCode, Grok, and Copilot CLI read the shared directory. MCP is written into the worktree: `.mcp.json` (Claude Code and Copilot CLI), `.codex/config.toml`, `.pi/mcp.json`, `opencode.json`, and `.grok/config.toml`. The command in those files is the installed binary (`phonon` by default), and the root is the absolute path of that worktree. `bash install.sh --test` and `bash install-agents.sh --test` check installer behavior offline.

## Commands & MCP

- Core queries: `phonon` (live status), `find`, `search` (add `--semantic` for hybrid lexical + vector ranking), `define`, `callers`, `map`, `pack` (exact-budgeted 3-tier context pack with `--prune` / `--tokens`), `tokens` (`--format ids` and `--format vec --dtype fp16|int8`), `status`, `daemon`, `setup`, `prefetch`, and `mcp`.
- `phonon mcp --root PATH` speaks MCP on stdio. Tool results use the same TOON format as the CLI (`find`, `search`, `define`, `callers`, `map`, `pack_context`, `status`, etc.) inside a JSON-RPC envelope. Closing the MCP process leaves the daemon running.
- While an index is incomplete, every command includes a `message` line in [TOON](https://toonformat.dev/) (for example `Search ready. Symbols 120/5000. Downloading nix grammar.`). `--json` prints the raw socket object for scripts.

## Local embeddings & hardware acceleration

- **Model profiles:** `gemma2` (default, EmbeddingGemma-300M quantized `q8` → 256-dim Matryoshka vectors), `qwen3` (opt-in, Qwen3-Embedding-0.6B recommended on ≥ 16 GB RAM with an accelerator), or `none` (lexical + AST only).
- **Zero-CGo ONNX Runtime (`1.23.2`):** Loaded dynamically via `purego` (`dlopen`) from `os.UserCacheDir()/phonon/runtime/1.23.2/`, alongside model files in `os.UserCacheDir()/phonon/models/<id>/`. All downloads are pinned by SHA-256. Machine defaults live in `os.UserConfigDir()/phonon/config.json` and can be overridden per invocation with `PHONON_MODEL`. Building with `-tags noembed` compiles out the embedding runtime.
- **Execution providers & fallback:** On daemon start, the runtime probes execution providers in order and falls back to `CPU` (logging one line to `.phonon/daemon.log`) if accelerator initialization fails:
  - **macOS (Apple Silicon):** `CoreML` → `CPU`
  - **macOS (Intel):** `CPU`
  - **Linux (`amd64`):** `CUDA` (requires host CUDA 12 + cuDNN 9) → `MIGraphX` (AMD `/dev/kfd`, requires host ROCm/MIGraphX) → `OpenVINO` → `CPU`
  - **Linux (`arm64`):** probes the same order and selects `CPU` (the pinned `arm64` runtime library includes CPU EP only)

## Debugging & telemetry

- **Phase timings & index size:** `phonon status --json` includes per-phase durations (`loadMs`, `walkMs`, `trigramMs`, `symbolMs`, `saveMs`), serialized snapshot size (`indexBytes`), embedding metrics (`filesEmbedded`, `chunksEmbedded`, `embedMs`, `accelerator`, `provider`, `model`), and error count (`errors`) in the `status` object.
- **Persistent index & debug log:** `.phonon/snapshot/` stores the lexical/symbol snapshot and `vectors.bin` (mmap-backed vector cache). `<root>/.phonon/daemon.log` records phase timings, snapshot sizes and counts (`files`, `trigrams`, `symbols`, `edges`), embedding batch reuse, incremental watch updates, and per-file `ERROR` lines (`stage`, `path`, `err`).

## Grammar packs

Symbol extraction loads native tree-sitter parsers. Those parsers are not compiled into the binary. The daemon is pinned to [tree-sitter-language-pack](https://docs.tree-sitter-language-pack.xberg.io/) 1.20.0. The first time a worktree contains a language, it downloads that language's parser and saves it under the user cache directory at `phonon/grammars/1.20.0/`. Later sessions and other worktrees open the cached file and do not download it again. The pack keeps the libraries in a versioned subdirectory of that folder.

- The first index of a new language needs network access. Text search and file-name search do not wait on that download.
- The downloaded files are native code. The daemon loads them into the indexing process. Treat the cache like a compiler toolchain, and do not point it at an untrusted mirror.
- Offline, or if a download fails, search still works. The status line says that language's grammar is unavailable, and names in that language come from a line-level outline until a later index finds the parser.
- A build with `-tags notreesitter` never downloads or loads a parser. Symbols then come only from the line outline.
- A parser panic, or a file the parser cannot parse, does not fall back to that outline.
