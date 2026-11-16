# Task: LSM dirty overlay for O(1) incremental watch swaps

- **id:** t17
- **slice:** mmap-store
- **status:** done

## Acceptance criteria

- [x] `Bitset` and `delta map[uint32][]uint32` let `Store.Swap` apply incremental updates on top of mmap-backed snapshots without decoding base postings.
- [x] `Snapshot.PostingIDs` merges filtered `base` postings with `delta` while preserving snapshot isolation for concurrent readers.
- [x] Small-batch file updates (`applySmallFileUpdate`) and unchanged `Symbols`/`Edges` reuse keep 50k-file incremental swaps under 2ms with minimal allocations (`BenchmarkIncrementalWatchSwap`).
- [x] `Store.Save` compacts `(base \ deleted) ∪ delta` into a new binary v2 snapshot and atomically transitions large/overlay stores to the fresh mapping.
