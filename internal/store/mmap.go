package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	binaryVersion = 2
	headerSize    = 96
	fileRecSize   = 56
	trigramRecSize = 12
	symbolRecSize = 48
	edgeRecSize   = 40

	flagTrigrammed uint32 = 1 << 0
	flagSymbolled  uint32 = 1 << 1
	flagHasHash    uint32 = 1 << 2
	flagSpanKnown  uint32 = 1 << 0

	// Small snapshots materialize Postings so unit tests inspect view.Postings directly;
	// larger snapshots serve LookupPosting lazily from mmap + overlay.
	materializeTrigramLimit = 4096
)

var binaryMagic = [8]byte{'C', 'T', 'X', 'E', 'N', 'G', 0, 2}

// MmapBase backs a memory-mapped binary v2 snapshot file.
type MmapBase struct {
	mu        sync.RWMutex
	data      []byte
	closed    bool
	strOff    uint64
	strEnd    uint64
	fileOff   uint64
	fileCount uint32
	triOff    uint64
	triCount  uint32
	postOff   uint64
	postEnd   uint64
	symOff    uint64
	symCount  uint32
	edgeOff   uint64
	edgeCount uint32
}

func openMmapBase(path string, expectedHash []byte) (*MmapBase, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if !info.Mode().IsRegular() || size < headerSize || size > math.MaxInt {
		return nil, fmt.Errorf("invalid snapshot size")
	}
	data, err := unix.Mmap(int(f.Fd()), 0, int(size), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = unix.Munmap(data)
		}
	}()

	sum := sha256.Sum256(data)
	if len(expectedHash) == 0 || !bytes.Equal(sum[:], expectedHash) {
		return nil, fmt.Errorf("snapshot hash mismatch")
	}
	base, err := parseHeaderAndValidate(data)
	if err != nil {
		return nil, err
	}
	cleanup = false
	runtime.SetFinalizer(base, func(b *MmapBase) { _ = b.Close() })
	return base, nil
}

func parseHeaderAndValidate(data []byte) (*MmapBase, error) {
	if len(data) < headerSize {
		return nil, fmt.Errorf("truncated header")
	}
	if !bytes.Equal(data[:8], binaryMagic[:]) {
		return nil, fmt.Errorf("bad magic")
	}
	if ver := binary.LittleEndian.Uint32(data[8:12]); ver != binaryVersion {
		return nil, fmt.Errorf("unsupported version %d", ver)
	}
	fileCount := binary.LittleEndian.Uint32(data[16:20])
	triCount := binary.LittleEndian.Uint32(data[20:24])
	symCount := binary.LittleEndian.Uint32(data[24:28])
	edgeCount := binary.LittleEndian.Uint32(data[28:32])
	strOff := binary.LittleEndian.Uint64(data[32:40])
	fileOff := binary.LittleEndian.Uint64(data[40:48])
	triOff := binary.LittleEndian.Uint64(data[48:56])
	postOff := binary.LittleEndian.Uint64(data[56:64])
	symOff := binary.LittleEndian.Uint64(data[64:72])
	edgeOff := binary.LittleEndian.Uint64(data[72:80])
	totalSize := binary.LittleEndian.Uint64(data[80:88])

	if totalSize != uint64(len(data)) {
		return nil, fmt.Errorf("size mismatch")
	}
	if strOff != headerSize || fileOff < strOff || triOff < fileOff || postOff < triOff || symOff < postOff || edgeOff < symOff || totalSize < edgeOff {
		return nil, fmt.Errorf("bad section order")
	}
	if uint64(fileCount)*fileRecSize != triOff-fileOff {
		return nil, fmt.Errorf("bad file table bounds")
	}
	if uint64(triCount)*trigramRecSize != postOff-triOff {
		return nil, fmt.Errorf("bad trigram table bounds")
	}
	if uint64(symCount)*symbolRecSize != edgeOff-symOff {
		return nil, fmt.Errorf("bad symbol table bounds")
	}
	if uint64(edgeCount)*edgeRecSize != totalSize-edgeOff {
		return nil, fmt.Errorf("bad edge table bounds")
	}
	postLen := symOff - postOff
	var prevGram uint32
	for i := uint32(0); i < triCount; i++ {
		off := triOff + uint64(i)*trigramRecSize
		gram := binary.LittleEndian.Uint32(data[off : off+4])
		relOff := binary.LittleEndian.Uint32(data[off+4 : off+8])
		count := binary.LittleEndian.Uint32(data[off+8 : off+12])
		if i > 0 && gram <= prevGram {
			return nil, fmt.Errorf("unsorted trigrams")
		}
		if count == 0 || uint64(relOff) > postLen || uint64(relOff)+uint64(count) > postLen {
			return nil, fmt.Errorf("bad posting entry bounds")
		}
		prevGram = gram
	}
	return &MmapBase{
		data:      data,
		strOff:    strOff,
		strEnd:    fileOff,
		fileOff:   fileOff,
		fileCount: fileCount,
		triOff:    triOff,
		triCount:  triCount,
		postOff:   postOff,
		postEnd:   symOff,
		symOff:    symOff,
		symCount:  symCount,
		edgeOff:   edgeOff,
		edgeCount: edgeCount,
	}, nil
}

// Close releases the memory mapping cleanly and is safe for concurrent callers.
func (m *MmapBase) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.data == nil {
		m.closed = true
		return nil
	}
	err := unix.Munmap(m.data)
	m.data = nil
	m.closed = true
	return err
}

// LookupPosting binary-searches the mapped trigram index and decodes delta-varint FileIDs.
func (m *MmapBase) LookupPosting(gram uint32) []uint32 {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.triCount == 0 {
		return nil
	}
	n := int(m.triCount)
	idx := sort.Search(n, func(i int) bool {
		off := m.triOff + uint64(i)*trigramRecSize
		return binary.LittleEndian.Uint32(m.data[off:off+4]) >= gram
	})
	if idx >= n {
		return nil
	}
	off := m.triOff + uint64(idx)*trigramRecSize
	if binary.LittleEndian.Uint32(m.data[off:off+4]) != gram {
		return nil
	}
	relOff := binary.LittleEndian.Uint32(m.data[off+4 : off+8])
	count := binary.LittleEndian.Uint32(m.data[off+8 : off+12])
	return decodePostingSlice(m.data[m.postOff+uint64(relOff):m.postEnd], count)
}

func (m *MmapBase) postingAtLocked(idx uint32) (uint32, []uint32) {
	off := m.triOff + uint64(idx)*trigramRecSize
	gram := binary.LittleEndian.Uint32(m.data[off : off+4])
	relOff := binary.LittleEndian.Uint32(m.data[off+4 : off+8])
	count := binary.LittleEndian.Uint32(m.data[off+8 : off+12])
	return gram, decodePostingSlice(m.data[m.postOff+uint64(relOff):m.postEnd], count)
}

func (m *MmapBase) AllPostings() []Posting {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.triCount == 0 {
		return nil
	}
	out := make([]Posting, m.triCount)
	for i := uint32(0); i < m.triCount; i++ {
		gram, ids := m.postingAtLocked(i)
		out[i] = Posting{Trigram: gram, FileIDs: ids}
	}
	return out
}

func decodePostingSlice(blob []byte, count uint32) []uint32 {
	out := make([]uint32, count)
	var prev uint32
	pos := 0
	for i := uint32(0); i < count; i++ {
		delta, n := binary.Uvarint(blob[pos:])
		if n <= 0 || delta == 0 {
			return nil
		}
		prev += uint32(delta)
		out[i] = prev
		pos += n
	}
	return out
}

func (m *MmapBase) decodeRecords() ([]FileRecord, []Symbol, []Edge, uint32, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, nil, nil, 0, false
	}
	arena := m.data[m.strOff:m.strEnd]
	files := make([]FileRecord, m.fileCount)
	var maxID uint32
	for i := uint32(0); i < m.fileCount; i++ {
		off := m.fileOff + uint64(i)*fileRecSize
		b := m.data[off : off+fileRecSize]
		id := binary.LittleEndian.Uint32(b[0:4])
		flags := binary.LittleEndian.Uint32(b[4:8])
		size := int64(binary.LittleEndian.Uint64(b[8:16]))
		mtime := int64(binary.LittleEndian.Uint64(b[16:24]))
		pathStr, ok := readString(arena, binary.LittleEndian.Uint32(b[24:28]), binary.LittleEndian.Uint32(b[28:32]))
		if !ok {
			return nil, nil, nil, 0, false
		}
		var hash []byte
		if flags&flagHasHash != 0 {
			hb, hok := readBytes(arena, binary.LittleEndian.Uint32(b[32:36]), binary.LittleEndian.Uint32(b[36:40]))
			if !hok {
				return nil, nil, nil, 0, false
			}
			hash = append([]byte(nil), hb...)
		}
		lower, lok := readString(arena, binary.LittleEndian.Uint32(b[40:44]), binary.LittleEndian.Uint32(b[44:48]))
		if !lok {
			return nil, nil, nil, 0, false
		}
		nameStart := int(binary.LittleEndian.Uint32(b[48:52]))
		files[i] = FileRecord{
			ID:         id,
			Path:       pathStr,
			Size:       size,
			Mtime:      mtime,
			Hash:       hash,
			Trigrammed: flags&flagTrigrammed != 0,
			Symbolled:  flags&flagSymbolled != 0,
			Lower:      lower,
			NameStart:  nameStart,
		}
		if id > maxID {
			maxID = id
		}
	}

	syms := make([]Symbol, m.symCount)
	for i := uint32(0); i < m.symCount; i++ {
		off := m.symOff + uint64(i)*symbolRecSize
		b := m.data[off : off+symbolRecSize]
		id := binary.LittleEndian.Uint64(b[0:8])
		fileID := binary.LittleEndian.Uint32(b[8:12])
		flags := binary.LittleEndian.Uint32(b[12:16])
		startLine := int(int32(binary.LittleEndian.Uint32(b[16:20])))
		endLine := int(int32(binary.LittleEndian.Uint32(b[20:24])))
		name, ok1 := readString(arena, binary.LittleEndian.Uint32(b[24:28]), binary.LittleEndian.Uint32(b[28:32]))
		kind, ok2 := readString(arena, binary.LittleEndian.Uint32(b[32:36]), binary.LittleEndian.Uint32(b[36:40]))
		sig, ok3 := readString(arena, binary.LittleEndian.Uint32(b[40:44]), binary.LittleEndian.Uint32(b[44:48]))
		if !ok1 || !ok2 || !ok3 {
			return nil, nil, nil, 0, false
		}
		syms[i] = Symbol{
			ID:        id,
			FileID:    fileID,
			Name:      name,
			Kind:      kind,
			StartLine: startLine,
			EndLine:   endLine,
			Sig:       sig,
			SpanKnown: flags&flagSpanKnown != 0,
		}
	}

	edges := make([]Edge, m.edgeCount)
	for i := uint32(0); i < m.edgeCount; i++ {
		off := m.edgeOff + uint64(i)*edgeRecSize
		b := m.data[off : off+edgeRecSize]
		from := binary.LittleEndian.Uint64(b[0:8])
		to := binary.LittleEndian.Uint64(b[8:16])
		kind, ok1 := readString(arena, binary.LittleEndian.Uint32(b[16:20]), binary.LittleEndian.Uint32(b[20:24]))
		conf, ok2 := readString(arena, binary.LittleEndian.Uint32(b[24:28]), binary.LittleEndian.Uint32(b[28:32]))
		unres, ok3 := readString(arena, binary.LittleEndian.Uint32(b[32:36]), binary.LittleEndian.Uint32(b[36:40]))
		if !ok1 || !ok2 || !ok3 {
			return nil, nil, nil, 0, false
		}
		edges[i] = Edge{
			Kind:       kind,
			From:       from,
			To:         to,
			Confidence: conf,
			Unresolved: unres,
		}
	}
	return files, syms, edges, maxID, true
}

func readBytes(arena []byte, off, length uint32) ([]byte, bool) {
	end := uint64(off) + uint64(length)
	if end > uint64(len(arena)) {
		return nil, false
	}
	return arena[off:end], true
}

func readString(arena []byte, off, length uint32) (string, bool) {
	b, ok := readBytes(arena, off, length)
	if !ok {
		return "", false
	}
	return string(b), true
}
