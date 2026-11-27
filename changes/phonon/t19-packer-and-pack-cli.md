# Task: 3-tier AST-pruned Packer and phonon pack CLI

- **id:** t19
- **slice:** tokens-bpe
- **status:** pending

## Acceptance criteria

- [ ] `internal/tokens` implements `Packer.Pack` selecting Focal (Tier 1), 1-hop Neighbor signatures (Tier 2), and Peripheral summaries (Tier 3) using lexical + fuzzy + PageRank ranking (and optional `VectorHit` inputs).
- [ ] `--prune` strips comment-only lines and collapses redundant blank lines while preserving exact line ranges and content-addressed `ChunkHash`.
- [ ] `Pack` never exceeds `--tokens N` as measured by the active `Tokenizer`, dropping Tier 3 then Tier 2 before truncating Tier 1, and sets `partial: true` when vectors are absent.
- [ ] `query.Request`, `daemon`, and `phonon pack` expose TOON (`focal`, `neighbors`, `peripheral`) and `--json` output with `--tokens`, `--tokenizer`, `--prune`, `--focal`, `--partial`, and `--fields`.
