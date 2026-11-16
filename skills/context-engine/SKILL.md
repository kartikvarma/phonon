---
name: context-engine
description: Use when finding a file, searching source text, looking up a definition, listing callers, or choosing what to read in a worktree indexed by context-engine (`ace`).
---

# context-engine (`ace`)

Run the `ace` CLI in the worktree. It starts that worktree's daemon.

| Ask | Command |
|---|---|
| File by name | `ace find QUERY` |
| Text | `ace search QUERY` |
| Definition | `ace define NAME` |
| Callers | `ace callers NAME` |
| What to read | `ace map QUERY` (add `--fields path,line` for locations) |
| Index state | `ace status` |

The reply is TOON. When `message` is not `Index ready.`, say that sentence before using the hits.

Use `--root ABSOLUTE` when the worktree is not the current directory. Flags are in `ace --help`.
