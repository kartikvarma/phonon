package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
)

type arenaSpan struct {
	off uint32
	len uint32
}

type arenaBuilder struct {
	buf  []byte
	seen map[string]arenaSpan
}

func newArenaBuilder() *arenaBuilder {
	return &arenaBuilder{seen: make(map[string]arenaSpan, 1024)}
}

func (a *arenaBuilder) addString(s string) (uint32, uint32, error) {
	if len(s) == 0 {
		return 0, 0, nil
	}
	if sp, ok := a.seen[s]; ok {
		return sp.off, sp.len, nil
	}
	if len(a.buf)+len(s) > math.MaxUint32 {
		return 0, 0, fmt.Errorf("string arena overflow")
	}
	off := uint32(len(a.buf))
	a.buf = append(a.buf, s...)
	sp := arenaSpan{off: off, len: uint32(len(s))}
	a.seen[s] = sp
	return sp.off, sp.len, nil
}

func (a *arenaBuilder) addBytes(b []byte) (uint32, uint32, error) {
	if len(b) == 0 {
		return 0, 0, nil
	}
	if len(a.buf)+len(b) > math.MaxUint32 {
		return 0, 0, fmt.Errorf("byte arena overflow")
	}
	off := uint32(len(a.buf))
	a.buf = append(a.buf, b...)
	return off, uint32(len(b)), nil
}

// writeBinaryPayload writes view to path in binary v2 format, compacting any overlay.
func writeBinaryPayload(path string, view *Snapshot) ([32]byte, error) {
	var zero [32]byte
	arena := newArenaBuilder()

	fileTable := make([]byte, len(view.Files)*fileRecSize)
	for i, rec := range view.Files {
		var flags uint32
		if rec.Trigrammed {
			flags |= flagTrigrammed
		}
		if rec.Symbolled {
			flags |= flagSymbolled
		}
		var hashOff, hashLen uint32
		if rec.Hash != nil {
			flags |= flagHasHash
			var err error
			hashOff, hashLen, err = arena.addBytes(rec.Hash)
			if err != nil {
				return zero, err
			}
		}
		pathOff, pathLen, err := arena.addString(rec.Path)
		if err != nil {
			return zero, err
		}
		lowerOff, lowerLen, err := arena.addString(rec.Lower)
		if err != nil {
			return zero, err
		}
		b := fileTable[i*fileRecSize : (i+1)*fileRecSize]
		binary.LittleEndian.PutUint32(b[0:4], rec.ID)
		binary.LittleEndian.PutUint32(b[4:8], flags)
		binary.LittleEndian.PutUint64(b[8:16], uint64(rec.Size))
		binary.LittleEndian.PutUint64(b[16:24], uint64(rec.Mtime))
		binary.LittleEndian.PutUint32(b[24:28], pathOff)
		binary.LittleEndian.PutUint32(b[28:32], pathLen)
		binary.LittleEndian.PutUint32(b[32:36], hashOff)
		binary.LittleEndian.PutUint32(b[36:40], hashLen)
		binary.LittleEndian.PutUint32(b[40:44], lowerOff)
		binary.LittleEndian.PutUint32(b[44:48], lowerLen)
		binary.LittleEndian.PutUint32(b[48:52], uint32(rec.NameStart))
	}

	symTable := make([]byte, len(view.Symbols)*symbolRecSize)
	for i, sym := range view.Symbols {
		nameOff, nameLen, err := arena.addString(sym.Name)
		if err != nil {
			return zero, err
		}
		kindOff, kindLen, err := arena.addString(sym.Kind)
		if err != nil {
			return zero, err
		}
		sigOff, sigLen, err := arena.addString(sym.Sig)
		if err != nil {
			return zero, err
		}
		var flags uint32
		if sym.SpanKnown {
			flags |= flagSpanKnown
		}
		b := symTable[i*symbolRecSize : (i+1)*symbolRecSize]
		binary.LittleEndian.PutUint64(b[0:8], sym.ID)
		binary.LittleEndian.PutUint32(b[8:12], sym.FileID)
		binary.LittleEndian.PutUint32(b[12:16], flags)
		binary.LittleEndian.PutUint32(b[16:20], uint32(int32(sym.StartLine)))
		binary.LittleEndian.PutUint32(b[20:24], uint32(int32(sym.EndLine)))
		binary.LittleEndian.PutUint32(b[24:28], nameOff)
		binary.LittleEndian.PutUint32(b[28:32], nameLen)
		binary.LittleEndian.PutUint32(b[32:36], kindOff)
		binary.LittleEndian.PutUint32(b[36:40], kindLen)
		binary.LittleEndian.PutUint32(b[40:44], sigOff)
		binary.LittleEndian.PutUint32(b[44:48], sigLen)
	}

	edgeTable := make([]byte, len(view.Edges)*edgeRecSize)
	for i, edge := range view.Edges {
		kindOff, kindLen, err := arena.addString(edge.Kind)
		if err != nil {
			return zero, err
		}
		confOff, confLen, err := arena.addString(edge.Confidence)
		if err != nil {
			return zero, err
		}
		unresOff, unresLen, err := arena.addString(edge.Unresolved)
		if err != nil {
			return zero, err
		}
		b := edgeTable[i*edgeRecSize : (i+1)*edgeRecSize]
		binary.LittleEndian.PutUint64(b[0:8], edge.From)
		binary.LittleEndian.PutUint64(b[8:16], edge.To)
		binary.LittleEndian.PutUint32(b[16:20], kindOff)
		binary.LittleEndian.PutUint32(b[20:24], kindLen)
		binary.LittleEndian.PutUint32(b[24:28], confOff)
		binary.LittleEndian.PutUint32(b[28:32], confLen)
		binary.LittleEndian.PutUint32(b[32:36], unresOff)
		binary.LittleEndian.PutUint32(b[36:40], unresLen)
	}

	trigramTable, postingsBuf, triCount, err := encodePostings(view)
	if err != nil {
		return zero, err
	}

	strOff := uint64(headerSize)
	filesOff := strOff + uint64(len(arena.buf))
	trigramsOff := filesOff + uint64(len(fileTable))
	postingsOff := trigramsOff + uint64(len(trigramTable))
	symbolsOff := postingsOff + uint64(len(postingsBuf))
	edgesOff := symbolsOff + uint64(len(symTable))
	totalSize := edgesOff + uint64(len(edgeTable))

	var hdr [headerSize]byte
	copy(hdr[:8], binaryMagic[:])
	binary.LittleEndian.PutUint32(hdr[8:12], binaryVersion)
	binary.LittleEndian.PutUint32(hdr[16:20], uint32(len(view.Files)))
	binary.LittleEndian.PutUint32(hdr[20:24], triCount)
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(len(view.Symbols)))
	binary.LittleEndian.PutUint32(hdr[28:32], uint32(len(view.Edges)))
	binary.LittleEndian.PutUint64(hdr[32:40], strOff)
	binary.LittleEndian.PutUint64(hdr[40:48], filesOff)
	binary.LittleEndian.PutUint64(hdr[48:56], trigramsOff)
	binary.LittleEndian.PutUint64(hdr[56:64], postingsOff)
	binary.LittleEndian.PutUint64(hdr[64:72], symbolsOff)
	binary.LittleEndian.PutUint64(hdr[72:80], edgesOff)
	binary.LittleEndian.PutUint64(hdr[80:88], totalSize)

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return zero, err
	}
	h := sha256.New()
	bw := bufio.NewWriterSize(f, 64<<10)
	mw := io.MultiWriter(bw, h)
	for _, chunk := range [][]byte{hdr[:], arena.buf, fileTable, trigramTable, postingsBuf, symTable, edgeTable} {
		if len(chunk) == 0 {
			continue
		}
		if _, err := mw.Write(chunk); err != nil {
			f.Close()
			return zero, err
		}
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		return zero, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return zero, err
	}
	if err := f.Close(); err != nil {
		return zero, err
	}
	copy(zero[:], h.Sum(nil))
	return zero, nil
}

func encodePostings(view *Snapshot) ([]byte, []byte, uint32, error) {
	var triBuf bytes.Buffer
	var postBuf bytes.Buffer
	var scratch [binary.MaxVarintLen32]byte
	var entry [trigramRecSize]byte
	var triCount uint32

	emit := func(gram uint32, ids []uint32) error {
		if len(ids) == 0 {
			return nil
		}
		if postBuf.Len() > math.MaxUint32 {
			return fmt.Errorf("postings section overflow")
		}
		relOff := uint32(postBuf.Len())
		var prev uint32
		for _, id := range ids {
			delta := id - prev
			prev = id
			n := binary.PutUvarint(scratch[:], uint64(delta))
			postBuf.Write(scratch[:n])
		}
		binary.LittleEndian.PutUint32(entry[0:4], gram)
		binary.LittleEndian.PutUint32(entry[4:8], relOff)
		binary.LittleEndian.PutUint32(entry[8:12], uint32(len(ids)))
		triBuf.Write(entry[:])
		triCount++
		return nil
	}

	if view.base == nil || len(view.Postings) > 0 {
		for _, p := range view.Postings {
			if err := emit(p.Trigram, p.FileIDs); err != nil {
				return nil, nil, 0, err
			}
		}
		return triBuf.Bytes(), postBuf.Bytes(), triCount, nil
	}

	deltaGrams := make([]uint32, 0, len(view.delta))
	for gram := range view.delta {
		deltaGrams = append(deltaGrams, gram)
	}
	slices.Sort(deltaGrams)

	base := view.base
	base.mu.RLock()
	defer base.mu.RUnlock()
	if base.closed {
		return nil, nil, 0, fmt.Errorf("base mapping closed during compaction")
	}

	bi, di := uint32(0), 0
	for bi < base.triCount || di < len(deltaGrams) {
		var baseGram uint32
		if bi < base.triCount {
			off := base.triOff + uint64(bi)*trigramRecSize
			baseGram = binary.LittleEndian.Uint32(base.data[off : off+4])
		}
		switch {
		case di == len(deltaGrams) || (bi < base.triCount && baseGram < deltaGrams[di]):
			gram, ids := base.postingAtLocked(bi)
			bi++
			if err := emit(gram, filterSortedIDs(ids, view.deleted)); err != nil {
				return nil, nil, 0, err
			}
		case bi == base.triCount || deltaGrams[di] < baseGram:
			gram := deltaGrams[di]
			di++
			if err := emit(gram, view.delta[gram]); err != nil {
				return nil, nil, 0, err
			}
		default:
			_, baseIDs := base.postingAtLocked(bi)
			gram := deltaGrams[di]
			bi++
			di++
			merged := mergeSortedUnique(filterSortedIDs(baseIDs, view.deleted), view.delta[gram])
			if err := emit(gram, merged); err != nil {
				return nil, nil, 0, err
			}
		}
	}
	return triBuf.Bytes(), postBuf.Bytes(), triCount, nil
}
