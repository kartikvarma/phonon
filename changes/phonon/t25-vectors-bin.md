# Task: vectors.bin codec and mmap VectorStore

- **id:** t25
- **slice:** vector-store
- **status:** pending

## Acceptance criteria

- [ ] `Save` writes `vectors.bin` to a temp file in the same directory and renames it into place.
- [ ] `Load` maps the file read-only with `unix.Mmap` and returns `false` when the magic, version, `totalSize`, `modelIDHash`, or `dims` disagree with the caller. A model switch from `gemma2` to `qwen3` discards the file.
- [ ] `Save` then `Load` round-trips every record. `Lookup(hash)` returns the fp16-decoded vector within `1e-3` of the input.
- [ ] `Swap` returns a new `Set` that replaces every chunk of the named files and drops deleted files. The receiver is unchanged.
- [ ] Each chunk stores a 1-bit sign sketch (`dims/8` bytes), int8 values with a `float32` scale, and fp16 values.

## Interfaces this task owns

- `VectorStore` — `vectors.Set`.

## Contract

```go
type Record struct {
    Hash      [32]byte
    FileID    uint32
    SymbolID  uint64
    StartLine uint32
    EndLine   uint32
    Tokens    uint32
    Flags     uint32
}

type Entry struct {
    Record
    Vec []float32
}

type Update struct {
    Files   map[uint32][]Entry // replaces every chunk of that file
    Deleted []uint32
}

func New(modelID string, dims int) *Set
func Load(path, modelID string, dims int) (*Set, bool)
func (s *Set) Save(path string) error
func (s *Set) Lookup(hash [32]byte) ([]float32, bool)
func (s *Set) Swap(u Update) *Set
func (s *Set) Len() int
func (s *Set) Files() int
```

Layout, little-endian, sections contiguous in this order. Strides are fixed, so section offsets are derived from `dims` and `chunkCount`:

| Section | Bytes |
|---|---|
| Header | 64: magic `PHNVEC\x00\x01` (8), version `1` (u32), dims (u32), chunkCount (u32), reserved (u32), `sha256(modelID)` (32), totalSize (u64) |
| Chunk table | 60 per chunk: hash (32), fileID (u32), symbolID (u64), startLine, endLine, tokenCount, flags (u32 each) |
| Binary codes | `dims/8` per chunk |
| Int8 | `dims` int8 then a `float32` scale per chunk |
| FP16 | `2*dims` per chunk |

`dims` must be a positive multiple of 8.

## Test plan

`go test -tags notreesitter ./internal/vectors`

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Files

- Create: `internal/vectors/vectors.go`, `internal/vectors/vectors_test.go`

## Notes

`Search` (sketch and int8 scan, fp16 rerank) moves to `hybrid-pack`.
