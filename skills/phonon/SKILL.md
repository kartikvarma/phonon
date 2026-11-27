---
name: phonon
description: Use when finding a file, searching source text, looking up a definition, listing callers, or choosing what to read in a worktree indexed by phonon.
---

# phonon

Run the `phonon` CLI in the worktree. It starts that worktree's daemon.

| Ask | Command |
|---|---|
| File by name | `phonon find QUERY` |
| Text | `phonon search QUERY` |
| Definition | `phonon define NAME` |
| Callers | `phonon callers NAME` |
| What to read | `phonon map QUERY` (add `--fields path,line` for locations) |
| Index state | `phonon status` |

The reply is TOON. When `message` is not `Index ready.`, say that sentence before using the hits.

Use `--root ABSOLUTE` when the worktree is not the current directory. Flags are in `phonon --help`.
