---
name: context-engine
description: Use when finding a file, searching source text, looking up a definition, listing callers, or choosing what to read in a worktree indexed by context-engine.
---

# context-engine

Run the `context-engine` CLI in the worktree. It starts that worktree's daemon.

| Ask | Command |
|---|---|
| File by name | `context-engine find QUERY` |
| Text | `context-engine search QUERY` |
| Definition | `context-engine define NAME` |
| Callers | `context-engine callers NAME` |
| What to read | `context-engine map QUERY` |
| Index state | `context-engine status` |

The reply is TOON. When `message` is not `Index ready.`, say that sentence before using the hits.

Use `--root ABSOLUTE` when the worktree is not the current directory. Flags are in `context-engine --help`.
