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

## Grammar packs

Symbol extraction loads native tree-sitter parsers. Those parsers are not all compiled into the binary. The first time a worktree contains a language, the daemon downloads that language's parser from a pinned release of [tree-sitter-language-pack](https://docs.tree-sitter-language-pack.xberg.io/) and saves it under the user cache directory (`context-engine/grammars/`). Later sessions and other worktrees open the cached file and do not download it again.

What that means when you run it:

- The first index of a new language needs network access. Text search and file-name search do not wait on that download.
- The downloaded files are native code. The daemon loads them into the indexing process. Treat the cache like a compiler toolchain, and do not point it at an untrusted mirror.
- Offline, or if a download fails, search still works. Names in that language fall back to a line-level outline until the parser is in the cache.
- A build with `-tags notreesitter` never downloads or loads a parser. Symbols then come only from the line outline.

While an index is incomplete, the CLI and each MCP tool result include a `message` line in [TOON](https://toonformat.dev/) (for example `Search ready. Symbols 120/5000. Downloading nix grammar.`). The MCP server also emits that line as a log notification for hosts that show server logs. `--json` prints the raw socket object for scripts.
