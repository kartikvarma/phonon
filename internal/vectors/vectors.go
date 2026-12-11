package vectors

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"golang.org/x/sys/unix"
)

const (
	headerSize = 64
	recordSize = 60
	version    = 1
	maxDims    = 65536
)

func validDims(dims int) bool { return dims > 0 && dims <= maxDims && dims%8 == 0 }

var magic = [8]byte{'P', 'H', 'N', 'V', 'E', 'C', 0, 1}

// Record is one chunk table row in vectors.bin.
type Record struct {
	Hash      [32]byte
	FileID    uint32
	SymbolID  uint64
	StartLine uint32
	EndLine   uint32
	Tokens    uint32
	Flags     uint32
}

// Entry is a record with its pooled, L2-normalized vector.
// A nil Vec in Swap reuses the encoded payload from the receiver by Record.Hash.
type Entry struct {
	Record
	Vec []float32
}

// Update replaces every chunk of each file in Files and drops every file in Deleted.
type Update struct {
	Files   map[uint32][]Entry
	Deleted []uint32
}

// row holds the encoded payloads. Slices may point into a read-only mapping.
type row struct {
	rec   Record
	code  []byte
	q     []byte
	scale float32
	half  []byte
}

type mapping struct{ data []byte }

// Set is an immutable vector store for one model and dimension.
type Set struct {
	model  [32]byte
	dims   int
	rows   []row
	byHash map[[32]byte]int
	m      *mapping // keeps mapped rows alive
}

// New returns an empty set. dims must be a positive multiple of 8.
func New(modelID string, dims int) *Set {
	return &Set{model: sha256.Sum256([]byte(modelID)), dims: dims, byHash: map[[32]byte]int{}}
}

// Len is the number of chunks.
func (s *Set) Len() int { return len(s.rows) }

// Dims returns the vector width, or 0 when s is nil.
func (s *Set) Dims() int {
	if s == nil {
		return 0
	}
	return s.dims
}

// Records returns a copy of all chunk records in the set.
func (s *Set) Records() []Record {
	if s == nil || len(s.rows) == 0 {
		return nil
	}
	out := make([]Record, len(s.rows))
	for i, r := range s.rows {
		out[i] = r.rec
	}
	return out
}

// Gather packs the raw quantized vectors for hashes in order as contiguous [N, D] bytes.
// Supported dtypes are "fp16" (little-endian uint16) and "int8" (with per-row float32 scales).
func (s *Set) Gather(hashes [][32]byte, dtype string) (tensor []byte, scales []float32, err error) {
	var stride int
	switch dtype {
	case "fp16":
	case "int8":
	default:
		return nil, nil, fmt.Errorf("unsupported dtype: %s", dtype)
	}
	if len(hashes) == 0 {
		return nil, nil, nil
	}
	if s == nil || s.dims <= 0 {
		return nil, nil, fmt.Errorf("empty vector set")
	}
	defer runtime.KeepAlive(s)
	stride = s.dims
	if dtype == "fp16" {
		stride = 2 * s.dims
	}
	if uint64(len(hashes)) > uint64(math.MaxInt)/uint64(stride) {
		return nil, nil, fmt.Errorf("tensor size overflow")
	}
	tensor = make([]byte, len(hashes)*stride)
	if dtype == "int8" {
		scales = make([]float32, len(hashes))
	}
	for i, h := range hashes {
		idx, ok := s.byHash[h]
		if !ok {
			return nil, nil, fmt.Errorf("missing chunk %x", h[:8])
		}
		r := s.rows[idx]
		if dtype == "fp16" {
			copy(tensor[i*stride:(i+1)*stride], r.half)
		} else {
			copy(tensor[i*stride:(i+1)*stride], r.q)
			scales[i] = r.scale
		}
	}
	return tensor, scales, nil
}

// Files is the number of distinct files with at least one chunk.
func (s *Set) Files() int {
	seen := map[uint32]bool{}
	for _, r := range s.rows {
		seen[r.rec.FileID] = true
	}
	return len(seen)
}

// Has reports whether hash is in the set.
func (s *Set) Has(hash [32]byte) bool {
	if s == nil {
		return false
	}
	_, ok := s.byHash[hash]
	return ok
}

// FileIDs returns the sorted distinct file IDs in the set.
func (s *Set) FileIDs() []uint32 {
	if s == nil {
		return nil
	}
	seen := make(map[uint32]bool)
	var ids []uint32
	for _, r := range s.rows {
		if !seen[r.rec.FileID] {
			seen[r.rec.FileID] = true
			ids = append(ids, r.rec.FileID)
		}
	}
	slices.Sort(ids)
	return ids
}

// Equal reports whether other has the same model, dimension, and encoded rows.
func (s *Set) Equal(other *Set) bool {
	if s == other {
		return true
	}
	if s == nil || other == nil || s.model != other.model || s.dims != other.dims || len(s.rows) != len(other.rows) {
		return false
	}
	for i, r := range s.rows {
		o := other.rows[i]
		if r.rec != o.rec || math.Float32bits(r.scale) != math.Float32bits(o.scale) ||
			!bytes.Equal(r.code, o.code) || !bytes.Equal(r.q, o.q) || !bytes.Equal(r.half, o.half) {
			return false
		}
	}
	return true
}

// Hit is one search result. Score is the fp16 cosine of the query.
type Hit struct {
	Record
	Score float32
}

// Search returns the limit nearest rows. Coarse rank is the int8 dot product,
// with sign-sketch Hamming breaking ties. The survivors are reranked by fp16 cosine.
// ponytail: scores every row; a bounded heap if query latency matters.
func (s *Set) Search(query []float32, limit int) ([]Hit, error) {
	if s == nil || limit < 1 {
		return nil, nil
	}
	defer runtime.KeepAlive(s)
	if len(query) != s.dims {
		return nil, fmt.Errorf("vector width %d, want %d", len(query), s.dims)
	}
	for _, f := range query {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return nil, fmt.Errorf("non-finite vector component")
		}
	}
	if len(s.rows) == 0 {
		return nil, nil
	}
	var peak float32
	for _, f := range query {
		peak = max(peak, float32(math.Abs(float64(f))))
	}
	if peak == 0 {
		return nil, nil
	}

	code, q, scale := encode(query)
	type coarse struct {
		idx   int
		score float64
		ham   int
	}
	pool := make([]coarse, len(s.rows))
	for i, r := range s.rows {
		var dot int
		for j := range s.dims {
			dot += int(int8(q[j])) * int(int8(r.q[j]))
		}
		pool[i] = coarse{i, float64(scale) * float64(r.scale) * float64(dot), hamming(code, r.code)}
	}
	slices.SortFunc(pool, func(a, b coarse) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.ham, b.ham); c != 0 {
			return c
		}
		return cmpRecord(s.rows[a.idx].rec, s.rows[b.idx].rec)
	})
	k := max(128, limit)
	if k > len(pool) {
		k = len(pool)
	}
	pool = pool[:k]

	qv := make([]float32, s.dims)
	var sum float64
	for _, f := range query {
		sum += float64(f) * float64(f)
	}
	inv := float32(1 / math.Sqrt(sum))
	for i, f := range query {
		qv[i] = f * inv
	}
	type fine struct {
		idx   int
		score float32
	}
	ranked := make([]fine, len(pool))
	for i, c := range pool {
		h := s.rows[c.idx].half
		var dot float64
		for j := range qv {
			dot += float64(qv[j]) * float64(halfToFloat(binary.LittleEndian.Uint16(h[2*j:])))
		}
		ranked[i] = fine{c.idx, float32(dot)}
	}
	slices.SortFunc(ranked, func(a, b fine) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return cmpRecord(s.rows[a.idx].rec, s.rows[b.idx].rec)
	})
	if limit > len(ranked) {
		limit = len(ranked)
	}
	hits := make([]Hit, limit)
	for i := range hits {
		hits[i] = Hit{Record: s.rows[ranked[i].idx].rec, Score: ranked[i].score}
	}
	return hits, nil
}

func hamming(a, b []byte) int {
	n := 0
	for i := range a {
		n += bits.OnesCount8(a[i] ^ b[i])
	}
	return n
}

func cmpRecord(a, b Record) int {
	if c := cmp.Compare(a.FileID, b.FileID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.SymbolID, b.SymbolID); c != 0 {
		return c
	}
	return bytes.Compare(a.Hash[:], b.Hash[:])
}

// Lookup returns the fp16-decoded vector for a chunk hash.
func (s *Set) Lookup(hash [32]byte) ([]float32, bool) {
	defer runtime.KeepAlive(s)
	i, ok := s.byHash[hash]
	if !ok {
		return nil, false
	}
	h := s.rows[i].half
	v := make([]float32, s.dims)
	for j := range v {
		v[j] = halfToFloat(binary.LittleEndian.Uint16(h[2*j:]))
	}
	return v, true
}

func (s *Set) record(hash [32]byte) (Record, bool) {
	i, ok := s.byHash[hash]
	if !ok {
		return Record{}, false
	}
	return s.rows[i].rec, true
}

// Swap returns a new set with u applied. The receiver is unchanged.
// Entries whose vector length is not dims are dropped.
func (s *Set) Swap(u Update) *Set {
	drop := map[uint32]bool{}
	for _, id := range u.Deleted {
		drop[id] = true
	}
	ids := make([]uint32, 0, len(u.Files))
	for id := range u.Files {
		drop[id] = true
		ids = append(ids, id)
	}
	slices.Sort(ids)
	next := &Set{model: s.model, dims: s.dims}
	usedBase := false
	for _, r := range s.rows {
		if !drop[r.rec.FileID] {
			next.rows = append(next.rows, r)
			usedBase = true
		}
	}
	for _, id := range ids {
		for _, e := range u.Files[id] {
			rec := e.Record
			rec.FileID = id
			if len(e.Vec) == 0 {
				if idx, ok := s.byHash[rec.Hash]; ok {
					prev := s.rows[idx]
					next.rows = append(next.rows, row{rec: rec, code: prev.code, q: prev.q, scale: prev.scale, half: prev.half})
					usedBase = true
				}
				continue
			}
			if len(e.Vec) != s.dims {
				continue
			}
			code, q, scale := encode(e.Vec)
			half := make([]byte, 2*s.dims)
			for j, f := range e.Vec {
				binary.LittleEndian.PutUint16(half[2*j:], floatToHalf(f))
			}
			next.rows = append(next.rows, row{rec: rec, code: code, q: q, scale: scale, half: half})
		}
	}
	if usedBase {
		next.m = s.m
	}
	slices.SortStableFunc(next.rows, func(a, b row) int {
		return cmp.Compare(a.rec.FileID, b.rec.FileID)
	})
	next.byHash = make(map[[32]byte]int, len(next.rows))
	for i, r := range next.rows {
		next.byHash[r.rec.Hash] = i
	}
	return next
}

func (s *Set) stride() uint64 {
	d := uint64(s.dims)
	return recordSize + d/8 + d + 4 + 2*d
}

// Save writes vectors.bin to a temp file beside path and renames it into place.
func (s *Set) Save(path string) error {
	if !validDims(s.dims) {
		return fmt.Errorf("invalid dims %d", s.dims)
	}
	if len(s.rows) > math.MaxUint32 {
		return fmt.Errorf("too many chunks %d", len(s.rows))
	}
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("vectors dir is a symlink or not a directory")
		}
	} else if !os.IsNotExist(err) {
		return err
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	_ = unix.Close(fd)

	n := uint64(len(s.rows))
	d := uint64(s.dims)
	buf := make([]byte, headerSize+n*s.stride())
	copy(buf, magic[:])
	le := binary.LittleEndian
	le.PutUint32(buf[8:], version)
	le.PutUint32(buf[12:], uint32(s.dims))
	le.PutUint32(buf[16:], uint32(n))
	copy(buf[24:56], s.model[:])
	le.PutUint64(buf[56:], uint64(len(buf)))
	tab, codes, ints, halves := s.sections(n)
	for i, r := range s.rows {
		ui := uint64(i)
		rec := buf[tab+ui*recordSize:]
		copy(rec, r.rec.Hash[:])
		le.PutUint32(rec[32:], r.rec.FileID)
		le.PutUint64(rec[36:], r.rec.SymbolID)
		le.PutUint32(rec[44:], r.rec.StartLine)
		le.PutUint32(rec[48:], r.rec.EndLine)
		le.PutUint32(rec[52:], r.rec.Tokens)
		le.PutUint32(rec[56:], r.rec.Flags)
		copy(buf[codes+ui*(d/8):], r.code)
		q := buf[ints+ui*(d+4):]
		copy(q, r.q)
		le.PutUint32(q[d:], math.Float32bits(r.scale))
		copy(buf[halves+ui*2*d:], r.half)
	}
	tmp, err := os.CreateTemp(dir, ".vectors-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s *Set) sections(n uint64) (tab, codes, ints, halves uint64) {
	d := uint64(s.dims)
	tab = headerSize
	codes = tab + n*recordSize
	ints = codes + n*d/8
	halves = ints + n*(d+4)
	return
}

// Load maps vectors.bin read-only. It returns false when the file is missing, malformed,
// or was written for another model or dimension.
func Load(path, modelID string, dims int) (*Set, bool) {
	if !validDims(dims) {
		return nil, false
	}
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, false
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < headerSize || info.Size() > math.MaxInt {
		return nil, false
	}
	data, err := unix.Mmap(int(f.Fd()), 0, int(info.Size()), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return nil, false
	}
	s := New(modelID, dims)
	le := binary.LittleEndian
	n := uint64(le.Uint32(data[16:]))
	stride := s.stride()
	rem := uint64(len(data)) - headerSize
	if !bytes.Equal(data[:8], magic[:]) || le.Uint32(data[8:]) != version ||
		le.Uint32(data[12:]) != uint32(dims) || !bytes.Equal(data[24:56], s.model[:]) ||
		le.Uint64(data[56:]) != uint64(len(data)) || rem%stride != 0 || n != rem/stride {
		_ = unix.Munmap(data)
		return nil, false
	}
	s.m = &mapping{data: data}
	runtime.SetFinalizer(s.m, func(m *mapping) { _ = unix.Munmap(m.data) })
	tab, codes, ints, halves := s.sections(n)
	d := uint64(dims)
	s.rows = make([]row, n)
	for i := range s.rows {
		ui := uint64(i)
		rec := data[tab+ui*recordSize:]
		var r Record
		copy(r.Hash[:], rec[:32])
		r.FileID = le.Uint32(rec[32:])
		r.SymbolID = le.Uint64(rec[36:])
		r.StartLine = le.Uint32(rec[44:])
		r.EndLine = le.Uint32(rec[48:])
		r.Tokens = le.Uint32(rec[52:])
		r.Flags = le.Uint32(rec[56:])
		c := codes + ui*(d/8)
		q := ints + ui*(d+4)
		h := halves + ui*2*d
		s.rows[i] = row{
			rec:   r,
			code:  data[c : c+d/8 : c+d/8],
			q:     data[q : q+d : q+d],
			scale: math.Float32frombits(le.Uint32(data[q+d:])),
			half:  data[h : h+2*d : h+2*d],
		}
		s.byHash[r.Hash] = i
	}
	return s, true
}

// encode returns the 1-bit sign sketch and the symmetric int8 quantization of v.
func encode(v []float32) (code []byte, q []byte, scale float32) {
	code = make([]byte, (len(v)+7)/8)
	q = make([]byte, len(v))
	var peak float32
	for i, f := range v {
		if f > 0 {
			code[i/8] |= 1 << (i % 8)
		}
		peak = max(peak, float32(math.Abs(float64(f))))
	}
	if peak == 0 {
		return code, q, 0
	}
	scale = peak / 127
	for i, f := range v {
		q[i] = byte(int8(max(-127, min(127, math.Round(float64(f/scale))))))
	}
	return code, q, scale
}

// floatToHalf converts to IEEE-754 binary16 with round-to-nearest-even.
func floatToHalf(f float32) uint16 {
	b := math.Float32bits(f)
	sign := uint16(b>>16) & 0x8000
	exp := int32(b>>23&0xff) - 127 + 15
	mant := b & 0x7fffff
	switch {
	case b&0x7fffffff == 0:
		return sign
	case b>>23&0xff == 0xff:
		if mant != 0 {
			return sign | 0x7e00
		}
		return sign | 0x7c00
	case exp >= 0x1f:
		return sign | 0x7c00
	case exp <= 0:
		if exp < -10 {
			return sign
		}
		mant |= 0x800000
		shift := uint32(14 - exp)
		half := mant >> shift
		rem := mant & (1<<shift - 1)
		mid := uint32(1) << (shift - 1)
		if rem > mid || (rem == mid && half&1 == 1) {
			half++
		}
		return sign | uint16(half)
	}
	half := uint32(exp)<<10 | mant>>13
	rem := mant & 0x1fff
	if rem > 0x1000 || (rem == 0x1000 && half&1 == 1) {
		half++ // a carry into the exponent rounds up to the next power of two or to infinity
	}
	return sign | uint16(half)
}

func halfToFloat(h uint16) float32 {
	sign := uint32(h&0x8000) << 16
	exp := uint32(h >> 10 & 0x1f)
	mant := uint32(h & 0x3ff)
	switch exp {
	case 0:
		f := float32(mant) / (1 << 24)
		if sign != 0 {
			f = -f
		}
		return f
	case 0x1f:
		return math.Float32frombits(sign | 0x7f800000 | mant<<13)
	}
	return math.Float32frombits(sign | (exp-15+127)<<23 | mant<<13)
}
