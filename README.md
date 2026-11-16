# context-engine

A resident Go process that indexes one worktree and answers path, content, and symbol queries through a CLI and an MCP server.

The approved design is in [docs/design.md](docs/design.md). Component specs:

- [Indexer](docs/design/01-indexer.md)
- [Store](docs/design/02-store.md)
- [Fuzzy finder](docs/design/03-fuzzy.md)
- [Content search](docs/design/04-search.md)
- [Symbol graph](docs/design/05-symbols.md)
- [Query API](docs/design/06-query-api.md)

This repository reimplements that behavior. It does not import or copy the px0 source tree.

## Install

The program is on the `dev` branch. `main` is the design baseline and does not contain the engine.

The repository is private, so GitHub will not serve this script to an anonymous `curl`. After `gh auth login`:

```sh
curl -fsSL -H "Authorization: Bearer $(gh auth token)" \
  https://raw.githubusercontent.com/kartikvarma/context-engine/dev/install.sh | bash
```

When the repository is public, the token header is unnecessary:

```sh
curl -fsSL https://raw.githubusercontent.com/kartikvarma/context-engine/dev/install.sh | bash
```

The script clones `dev`, builds the `ace` binary, and puts it in `~/.local/bin`. It needs Git and Go 1.26 or newer. A C compiler (`cc`, `gcc`, or `clang`) builds the tree-sitter path. Without one, or with `CONTEXT_ENGINE_TAGS=notreesitter`, symbols come from the line outline. `BINDIR` changes the destination. `CONTEXT_ENGINE_REF` changes the branch.

It then asks how agents should use the engine. The recommended answer is a skill, which tells the agent to run `ace` in the current worktree. The other answer is MCP, which registers `ace mcp --root` for one worktree. The question is read from the terminal, because `curl | bash` has already taken standard input. Without a terminal, set `CONTEXT_ENGINE_AGENT` to `skill`, `mcp`, `both`, or `skip`. `CONTEXT_ENGINE_HOSTS` picks from `claude`, `codex`, `pi`, `opencode`, `grok`, and `copilot` (Copilot CLI is the GitHub agent). `CONTEXT_ENGINE_ROOT` is the MCP worktree and defaults to the current directory.

The skill is copied to `~/.agents/skills/context-engine/`. Claude Code, Codex, and Pi also get a link in their own skill directory. OpenCode, Grok, and Copilot CLI read the shared directory. MCP is written into the worktree: `.mcp.json` (Claude Code and Copilot CLI), `.codex/config.toml`, `.pi/mcp.json`, `opencode.json`, and `.grok/config.toml`. The command in those files is the installed binary (`ace` by default), and the root is the absolute path of that worktree. `bash install-agents.sh --test` checks that setup.

The commands are `ace` (live status), `find`, `search`, `define`, `callers`, `map`, `status`, `daemon`, and `mcp`. `ace mcp --root PATH` speaks MCP on stdio. Tool results are the same TOON as the CLI. The JSON-RPC envelope stays JSON. Closing the MCP process leaves the daemon running.

## Debugging & telemetry

- **Phase timings & index size:** `ace status --json` includes per-phase durations (`loadMs`, `walkMs`, `trigramMs`, `symbolMs`, `saveMs`), serialized snapshot payload size (`indexBytes`), and error count (`errors`) in the `status` object.
- **Persistent debug log:** `<root>/.context-engine/daemon.log` records phase completion durations, snapshot byte sizes and record counts (`files`, `trigrams`, `symbols`, `edges`), incremental watch updates, and detailed per-file `ERROR` lines (`stage`, `path`, `err`).

## Grammar packs

Symbol extraction loads native tree-sitter parsers. Those parsers are not compiled into the binary. The daemon is pinned to [tree-sitter-language-pack](https://docs.tree-sitter-language-pack.xberg.io/) 1.20.0. The first time a worktree contains a language, it downloads that language's parser and saves it under the user cache directory at `context-engine/grammars/1.20.0/`. Later sessions and other worktrees open the cached file and do not download it again. The pack keeps the libraries in a versioned subdirectory of that folder.

- The first index of a new language needs network access. Text search and file-name search do not wait on that download.
- The downloaded files are native code. The daemon loads them into the indexing process. Treat the cache like a compiler toolchain, and do not point it at an untrusted mirror.
- Offline, or if a download fails, search still works. The status line says that language's grammar is unavailable, and names in that language come from a line-level outline until a later index finds the parser.
- A build with `-tags notreesitter` never downloads or loads a parser. Symbols then come only from the line outline.
- A parser panic, or a file the parser cannot parse, does not fall back to that outline.

While an index is incomplete, every command includes a `message` line in [TOON](https://toonformat.dev/) (for example `Search ready. Symbols 120/5000. Downloading nix grammar.`). `--json` prints the raw socket object for scripts.
