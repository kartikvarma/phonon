# Task: Flat trigram extraction and single-pass posting swap

- **id:** t12
- **slice:** fast-index
- **status:** done

## Acceptance criteria

- [x] `search.Trigrams` folds ASCII in registers into a flat pre-sized `[]uint32` slice sorted and compacted in place without per-file hash map allocations.
- [x] `store.Store.Swap` filters postings in a single pass with slice-capacity caps (`ids[:len:len]`), sorts `Update.Grams` monotonically by `FileID`, and tracks `touched` trigrams for sorting.
- [x] Existing snapshot immutability tests pass under `-race`, and `BenchmarkSwapColdPostings` measures 10k cold posting swaps well under 300ms.
