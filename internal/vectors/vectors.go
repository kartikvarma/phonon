package vectors

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	"golang.org/x/sys/unix"
)

const (
	headerSize = 64
	recordSize = 60
	version    = 1
)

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

// Files is the number of distinct files with at least one chunk.
func (s *Set) Files() int {
	seen := map[uint32]bool{}
	for _, r := range s.rows {
		seen[r.rec.FileID] = true
	}
	return len(seen)
}

// Lookup returns the fp16-decoded vector for a chunk hash.
func (s *Set) Lookup(hash [32]byte) ([]float32, bool) {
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
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	next := &Set{model: s.model, dims: s.dims, m: s.m}
	for _, r := range s.rows {
		if !drop[r.rec.FileID] {
			next.rows = append(next.rows, r)
		}
	}
	for _, id := range ids {
		for _, e := range u.Files[id] {
			if len(e.Vec) != s.dims {
				continue
			}
			code, q, scale := encode(e.Vec)
			half := make([]byte, 2*s.dims)
			for j, f := range e.Vec {
				binary.LittleEndian.PutUint16(half[2*j:], floatToHalf(f))
			}
			rec := e.Record
			rec.FileID = id
			next.rows = append(next.rows, row{rec: rec, code: code, q: int8Bytes(q), scale: scale, half: half})
		}
	}
	next.byHash = make(map[[32]byte]int, len(next.rows))
	for i, r := range next.rows {
		next.byHash[r.rec.Hash] = i
	}
	return next
}

func (s *Set) stride() uint64 { return uint64(recordSize + s.dims/8 + s.dims + 4 + 2*s.dims) }

// Save writes vectors.bin to a temp file beside path and renames it into place.
func (s *Set) Save(path string) error {
	n := uint64(len(s.rows))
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
		rec := buf[tab+uint64(i)*recordSize:]
		copy(rec, r.rec.Hash[:])
		le.PutUint32(rec[32:], r.rec.FileID)
		le.PutUint64(rec[36:], r.rec.SymbolID)
		le.PutUint32(rec[44:], r.rec.StartLine)
		le.PutUint32(rec[48:], r.rec.EndLine)
		le.PutUint32(rec[52:], r.rec.Tokens)
		le.PutUint32(rec[56:], r.rec.Flags)
		copy(buf[codes+uint64(i*s.dims/8):], r.code)
		q := buf[ints+uint64(i*(s.dims+4)):]
		copy(q, r.q)
		le.PutUint32(q[s.dims:], math.Float32bits(r.scale))
		copy(buf[halves+uint64(i*2*s.dims):], r.half)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vectors-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf); err != nil {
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
	if dims <= 0 || dims%8 != 0 {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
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
	if !bytes.Equal(data[:8], magic[:]) || le.Uint32(data[8:]) != version ||
		le.Uint32(data[12:]) != uint32(dims) || !bytes.Equal(data[24:56], s.model[:]) ||
		le.Uint64(data[56:]) != uint64(len(data)) || headerSize+n*s.stride() != uint64(len(data)) {
		_ = unix.Munmap(data)
		return nil, false
	}
	s.m = &mapping{data: data}
	runtime.SetFinalizer(s.m, func(m *mapping) { _ = unix.Munmap(m.data) })
	tab, codes, ints, halves := s.sections(n)
	s.rows = make([]row, n)
	for i := range s.rows {
		rec := data[tab+uint64(i)*recordSize:]
		var r Record
		copy(r.Hash[:], rec[:32])
		r.FileID = le.Uint32(rec[32:])
		r.SymbolID = le.Uint64(rec[36:])
		r.StartLine = le.Uint32(rec[44:])
		r.EndLine = le.Uint32(rec[48:])
		r.Tokens = le.Uint32(rec[52:])
		r.Flags = le.Uint32(rec[56:])
		c := codes + uint64(i*dims/8)
		q := ints + uint64(i*(dims+4))
		h := halves + uint64(i*2*dims)
		s.rows[i] = row{
			rec:   r,
			code:  data[c : c+uint64(dims/8) : c+uint64(dims/8)],
			q:     data[q : q+uint64(dims) : q+uint64(dims)],
			scale: math.Float32frombits(le.Uint32(data[q+uint64(dims):])),
			half:  data[h : h+uint64(2*dims) : h+uint64(2*dims)],
		}
		s.byHash[r.Hash] = i
	}
	return s, true
}

// encode returns the 1-bit sign sketch and the symmetric int8 quantization of v.
func encode(v []float32) (code []byte, q []int8, scale float32) {
	code = make([]byte, (len(v)+7)/8)
	q = make([]int8, len(v))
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
		q[i] = int8(max(-127, min(127, math.Round(float64(f/scale)))))
	}
	return code, q, scale
}

func int8Bytes(q []int8) []byte {
	b := make([]byte, len(q))
	for i, v := range q {
		b[i] = byte(v)
	}
	return b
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
