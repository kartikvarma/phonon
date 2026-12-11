package vectors

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func vec(seed float32, dims int) []float32 {
	v := make([]float32, dims)
	var sum float64
	for i := range v {
		v[i] = float32(math.Sin(float64(seed) + float64(i)))
		sum += float64(v[i] * v[i])
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(sum))
	}
	return v
}

func entry(file uint32, text string, seed float32) Entry {
	return Entry{Record: Record{Hash: sha256.Sum256([]byte(text)), FileID: file, SymbolID: uint64(file)<<32 | 1, StartLine: 3, EndLine: 9, Tokens: 42}, Vec: vec(seed, 16)}
}

func TestVectorsRoundTripAndInvalidate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vectors.bin")
	a, b, c := entry(1, "a", 1), entry(1, "b", 2), entry(2, "c", 3)
	empty := New("gemma2", 16)
	s := empty.Swap(Update{Files: map[uint32][]Entry{1: {a, b}, 2: {c}}})
	if empty.Len() != 0 || s.Len() != 3 || s.Files() != 2 {
		t.Fatalf("len: empty=%d s=%d files=%d", empty.Len(), s.Len(), s.Files())
	}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	got, ok := Load(path, "gemma2", 16)
	if !ok || got.Len() != 3 {
		t.Fatalf("load ok=%v", ok)
	}
	for _, e := range []Entry{a, b, c} {
		v, ok := got.Lookup(e.Hash)
		if !ok {
			t.Fatalf("missing %x", e.Hash[:4])
		}
		for i := range v {
			if math.Abs(float64(v[i]-e.Vec[i])) > 1e-3 {
				t.Fatalf("component %d = %v want %v", i, v[i], e.Vec[i])
			}
		}
	}
	rec, ok := got.record(c.Hash)
	if !ok || rec != c.Record {
		t.Fatalf("record = %+v want %+v", rec, c.Record)
	}

	// Replace file 1 with one edited chunk and delete file 2. The loaded set is unchanged.
	d := entry(1, "d", 4)
	next := got.Swap(Update{Files: map[uint32][]Entry{1: {a, d}}, Deleted: []uint32{2}})
	if _, ok := next.Lookup(b.Hash); ok {
		t.Fatal("replaced chunk survived")
	}
	if _, ok := next.Lookup(c.Hash); ok {
		t.Fatal("deleted file survived")
	}
	if _, ok := got.Lookup(c.Hash); !ok || next.Len() != 2 {
		t.Fatalf("swap mutated receiver or wrong len %d", next.Len())
	}
	if err := next.Save(path); err != nil {
		t.Fatal(err)
	}
	if again, ok := Load(path, "gemma2", 16); !ok || again.Len() != 2 {
		t.Fatal("reload after swap failed")
	}

	if _, ok := Load(path, "qwen3", 16); ok {
		t.Fatal("model switch must invalidate")
	}
	if _, ok := Load(path, "gemma2", 32); ok {
		t.Fatal("dims switch must invalidate")
	}
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, raw[:len(raw)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Load(path, "gemma2", 16); ok {
		t.Fatal("truncated file must invalidate")
	}
	if _, ok := Load(filepath.Join(t.TempDir(), "missing.bin"), "gemma2", 16); ok {
		t.Fatal("missing file must not load")
	}
}

func TestHalfAndQuantize(t *testing.T) {
	for _, f := range []float32{0, 1, -1, 0.5, 65504, 1e-5, -0.33333} {
		if got := halfToFloat(floatToHalf(f)); math.Abs(float64(got-f)) > math.Abs(float64(f))*1e-3+1e-7 {
			t.Fatalf("half(%v) = %v", f, got)
		}
	}
	v := vec(5, 16)
	code, q, scale := encode(v)
	for i := range v {
		if (code[i/8]>>(i%8)&1 == 1) != (v[i] > 0) {
			t.Fatalf("sign bit %d", i)
		}
		if math.Abs(float64(float32(int8(q[i]))*scale-v[i])) > float64(scale) {
			t.Fatalf("int8 %d", i)
		}
	}
}

func TestLoadRejectsSymlinkFIFOAndHugeDims(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.bin")
	s := New("gemma2", 16).Swap(Update{Files: map[uint32][]Entry{1: {entry(1, "a", 1)}}})
	if err := s.Save(realPath); err != nil {
		t.Fatal(err)
	}

	linkPath := filepath.Join(dir, "link.bin")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, ok := Load(linkPath, "gemma2", 16); ok {
		t.Fatal("Load followed symlinked file")
	}

	linkDir := filepath.Join(dir, "linkdir")
	if err := os.Symlink(dir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, ok := Load(filepath.Join(linkDir, "real.bin"), "gemma2", 16); ok {
		t.Fatal("Load followed symlinked parent directory")
	}
	if err := s.Save(filepath.Join(linkDir, "out.bin")); err == nil {
		t.Fatal("Save followed symlinked parent directory")
	}

	fifoPath := filepath.Join(dir, "pipe.bin")
	if err := unix.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		_, ok := Load(fifoPath, "gemma2", 16)
		done <- ok
	}()
	if ok := <-done; ok {
		t.Fatal("Load accepted FIFO")
	}

	hugeHdr := make([]byte, headerSize)
	copy(hugeHdr, magic[:])
	binary.LittleEndian.PutUint32(hugeHdr[8:], version)
	binary.LittleEndian.PutUint32(hugeHdr[12:], uint32(1<<30))
	modelHash := sha256.Sum256([]byte("gemma2"))
	copy(hugeHdr[24:56], modelHash[:])
	binary.LittleEndian.PutUint64(hugeHdr[56:], headerSize)
	hugePath := filepath.Join(dir, "huge.bin")
	if err := os.WriteFile(hugePath, hugeHdr, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Load(hugePath, "gemma2", 1<<30); ok {
		t.Fatal("Load accepted huge dims")
	}
	if err := New("gemma2", 0).Save(filepath.Join(dir, "zero.bin")); err == nil {
		t.Fatal("Save accepted zero dims")
	}
}

func TestSearch(t *testing.T) {
	dims := 8
	query := make([]float32, dims)
	query[0] = 1

	var none *Set
	if hits, err := none.Search(query, 1); err != nil || hits != nil {
		t.Fatalf("nil set: hits=%v err=%v", hits, err)
	}
	empty := New("gemma2", dims)
	if hits, err := empty.Search(query, 1); err != nil || hits != nil {
		t.Fatalf("empty: hits=%v err=%v", hits, err)
	}
	if hits, err := empty.Search(query, 0); err != nil || hits != nil {
		t.Fatalf("limit: hits=%v err=%v", hits, err)
	}
	if hits, err := empty.Search(make([]float32, dims), 1); err != nil || hits != nil {
		t.Fatalf("zero: hits=%v err=%v", hits, err)
	}
	if _, err := empty.Search(make([]float32, 4), 1); err == nil || err.Error() != "vector width 4, want 8" {
		t.Fatalf("width: %v", err)
	}
	nan := make([]float32, dims)
	nan[0] = float32(math.NaN())
	if _, err := empty.Search(nan, 1); err == nil || err.Error() != "non-finite vector component" {
		t.Fatalf("nan: %v", err)
	}
	inf := make([]float32, dims)
	inf[0] = float32(math.Inf(1))
	if _, err := empty.Search(inf, 1); err == nil || err.Error() != "non-finite vector component" {
		t.Fatalf("inf: %v", err)
	}

	exact := append([]float32(nil), query...)
	tilted := []float32{1, 0.5, 0, 0, 0, 0, 0, 0}
	files := map[uint32][]Entry{}
	for id := uint32(2); id <= 129; id++ {
		files[id] = []Entry{searchEntry(id, exact)}
	}
	files[1] = []Entry{searchEntry(1, tilted)}
	files[200] = []Entry{searchEntry(200, []float32{-1, 0, 0, 0, 0, 0, 0, 0})}
	wide := New("gemma2", dims).Swap(Update{Files: files})
	if hits, err := wide.Search(query, 0); err != nil || hits != nil {
		t.Fatalf("zero on set: hits=%v err=%v", hits, err)
	}
	got, err := wide.Search(query, 128)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 128 {
		t.Fatalf("len %d", len(got))
	}
	for _, hit := range got {
		if hit.FileID == 1 || hit.FileID == 200 {
			t.Fatalf("coarse reject survived: file %d", hit.FileID)
		}
	}
	if got[0].FileID != 2 || math.Abs(float64(got[0].Score-1)) > 1e-3 {
		t.Fatalf("first = file %d score %v", got[0].FileID, got[0].Score)
	}
	one, err := wide.Search(query, 1)
	if err != nil || len(one) != 1 || one[0].FileID != 2 {
		t.Fatalf("limit 1: %+v err=%v", one, err)
	}
	if wide.Len() != 130 {
		t.Fatal("search mutated the set")
	}

	// file 10 has the higher fp16 cosine. file 11 has the higher int8 score.
	betterFine := unit8(0.06651312, 0.9976969)
	betterCoarse := unit8(0.06237343, 0.9979749)
	small := New("gemma2", dims).Swap(Update{Files: map[uint32][]Entry{
		10: {searchEntry(10, betterFine)},
		11: {searchEntry(11, betterCoarse)},
	}})
	fine := fineOrder(small, query)
	coarse := coarseOrder(small, query)
	if len(fine) != 2 || fine[0] == coarse[0] {
		t.Fatalf("fixture did not separate orders fine=%v coarse=%v", fine, coarse)
	}
	ranked, err := small.Search(query, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(ranked) != 2 || ranked[0].FileID != fine[0] || ranked[1].FileID != fine[1] {
		t.Fatalf("order = %d,%d want %v", ranked[0].FileID, ranked[1].FileID, fine)
	}
	if math.Abs(float64(ranked[0].Score-fineScore(small, query, fine[0]))) > 1e-5 {
		t.Fatalf("score %v", ranked[0].Score)
	}

	path := filepath.Join(t.TempDir(), "vectors.bin")
	if err := small.Save(path); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded, ok := Load(path, "gemma2", dims)
	if !ok {
		t.Fatal("load")
	}
	if _, err := loaded.Search(query, 2); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("search mutated vectors.bin")
	}
}

func searchEntry(file uint32, v []float32) Entry {
	return Entry{Record: Record{
		Hash:      sha256.Sum256([]byte{byte(file), byte(file >> 8)}),
		FileID:    file,
		SymbolID:  uint64(file),
		StartLine: 1,
		EndLine:   2,
	}, Vec: v}
}

func unit8(a, b float32) []float32 {
	v := []float32{a, b, 0, 0, 0, 0, 0, 0}
	var sum float64
	for _, f := range v {
		sum += float64(f) * float64(f)
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
	return v
}

func fineOrder(s *Set, query []float32) []uint32 {
	qv := unitQuery(query)
	type row struct {
		file  uint32
		score float32
	}
	rows := make([]row, len(s.rows))
	for i, r := range s.rows {
		var dot float64
		for j := range qv {
			dot += float64(qv[j]) * float64(halfToFloat(binary.LittleEndian.Uint16(r.half[2*j:])))
		}
		rows[i] = row{r.rec.FileID, float32(dot)}
	}
	slices.SortFunc(rows, func(a, b row) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return int(a.file) - int(b.file)
	})
	out := make([]uint32, len(rows))
	for i, r := range rows {
		out[i] = r.file
	}
	return out
}

func fineScore(s *Set, query []float32, file uint32) float32 {
	qv := unitQuery(query)
	for _, r := range s.rows {
		if r.rec.FileID != file {
			continue
		}
		var dot float64
		for j := range qv {
			dot += float64(qv[j]) * float64(halfToFloat(binary.LittleEndian.Uint16(r.half[2*j:])))
		}
		return float32(dot)
	}
	return 0
}

func coarseOrder(s *Set, query []float32) []uint32 {
	_, q, scale := encode(query)
	type row struct {
		file  uint32
		score float64
	}
	rows := make([]row, len(s.rows))
	for i, r := range s.rows {
		var dot int
		for j := range q {
			dot += int(int8(q[j])) * int(int8(r.q[j]))
		}
		rows[i] = row{r.rec.FileID, float64(scale) * float64(r.scale) * float64(dot)}
	}
	slices.SortFunc(rows, func(a, b row) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return int(a.file) - int(b.file)
	})
	out := make([]uint32, len(rows))
	for i, r := range rows {
		out[i] = r.file
	}
	return out
}

func unitQuery(v []float32) []float32 {
	out := append([]float32(nil), v...)
	var sum float64
	for _, f := range out {
		sum += float64(f) * float64(f)
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range out {
		out[i] *= inv
	}
	return out
}

func TestSwapReusesEncodedBytesIdentically(t *testing.T) {
	dir := t.TempDir()
	path1 := filepath.Join(dir, "v1.bin")
	path2 := filepath.Join(dir, "v2.bin")

	// Include a tiny positive component (1e-9) that flushes to 0 in fp16 so Lookup
	// round-tripping would flip its 1-bit sign sketch bit if re-encoded.
	v := make([]float32, 16)
	v[0] = 1
	v[1] = 1e-9
	rec := Record{Hash: sha256.Sum256([]byte("tiny")), FileID: 1, SymbolID: 11, StartLine: 1, EndLine: 4, Tokens: 7}
	s1 := New("gemma2", 16).Swap(Update{Files: map[uint32][]Entry{1: {{Record: rec, Vec: v}}}})
	if err := s1.Save(path1); err != nil {
		t.Fatal(err)
	}
	loaded, ok := Load(path1, "gemma2", 16)
	if !ok || !loaded.Has(rec.Hash) {
		t.Fatalf("Load ok=%v has=%v", ok, loaded.Has(rec.Hash))
	}
	swapped := loaded.Swap(Update{Files: map[uint32][]Entry{1: {{Record: rec}}}})
	if !swapped.Equal(loaded) {
		t.Fatal("reused Swap did not preserve exact encoded row")
	}
	if err := swapped.Save(path2); err != nil {
		t.Fatal(err)
	}
	raw1, err := os.ReadFile(path1)
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := os.ReadFile(path2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatal("re-saved unchanged set was not byte-identical")
	}
}

func TestGatherFP16AndInt8(t *testing.T) {
	var nilSet *Set
	if nilSet.Dims() != 0 || nilSet.Records() != nil {
		t.Fatal("nil set Dims/Records should be zero/nil")
	}
	if _, _, err := nilSet.Gather([][32]byte{{1}}, "fp16"); err == nil {
		t.Fatal("expected error gathering from nil set")
	}

	empty := New("gemma2", 16)
	if empty.Dims() != 16 || empty.Records() != nil {
		t.Fatalf("empty Dims=%d Records=%v", empty.Dims(), empty.Records())
	}
	if tensor, scales, err := empty.Gather(nil, "fp16"); err != nil || tensor != nil || scales != nil {
		t.Fatalf("empty hashes gather = (%v, %v, %v)", tensor, scales, err)
	}
	if _, _, err := empty.Gather([][32]byte{{1}}, "bf16"); err == nil {
		t.Fatal("expected unsupported dtype error")
	}
	if _, _, err := empty.Gather([][32]byte{{1}}, "fp16"); err == nil {
		t.Fatal("expected missing chunk error")
	}

	a, b, c := entry(1, "ga", 1), entry(1, "gb", 2), entry(2, "gc", 3)
	s := empty.Swap(Update{Files: map[uint32][]Entry{1: {a, b}, 2: {c}}})
	recs := s.Records()
	if len(recs) != 3 {
		t.Fatalf("Records len=%d, want 3", len(recs))
	}
	recs[0].FileID = 999
	if s.Records()[0].FileID == 999 {
		t.Fatal("Records did not return a defensive copy")
	}

	checkSet := func(label string, set *Set) {
		t.Helper()
		hashes := [][32]byte{c.Hash, a.Hash}
		fp16Bytes, scales, err := set.Gather(hashes, "fp16")
		if err != nil || scales != nil {
			t.Fatalf("%s fp16 Gather err=%v scales=%v", label, err, scales)
		}
		if len(fp16Bytes) != 2*16*2 {
			t.Fatalf("%s fp16 len=%d, want %d", label, len(fp16Bytes), 2*16*2)
		}
		for i, h := range hashes {
			want, ok := set.Lookup(h)
			if !ok {
				t.Fatalf("%s missing lookup %x", label, h[:4])
			}
			for j := range 16 {
				got := halfToFloat(binary.LittleEndian.Uint16(fp16Bytes[(i*16+j)*2:]))
				if got != want[j] {
					t.Fatalf("%s fp16[%d][%d] = %v, want %v", label, i, j, got, want[j])
				}
			}
		}

		int8Bytes, scales, err := set.Gather(hashes, "int8")
		if err != nil {
			t.Fatalf("%s int8 Gather err=%v", label, err)
		}
		if len(int8Bytes) != 2*16 || len(scales) != 2 {
			t.Fatalf("%s int8 len=%d scales=%d", label, len(int8Bytes), len(scales))
		}
		origs := [][]float32{c.Vec, a.Vec}
		for i, orig := range origs {
			for j := range 16 {
				deq := float32(int8(int8Bytes[i*16+j])) * scales[i]
				if math.Abs(float64(deq-orig[j])) > float64(scales[i])+1e-6 {
					t.Fatalf("%s int8[%d][%d] = %v, want ~%v (scale %v)", label, i, j, deq, orig[j], scales[i])
				}
			}
		}
	}

	checkSet("memory", s)

	path := filepath.Join(t.TempDir(), "vectors.bin")
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, ok := Load(path, "gemma2", 16)
	if !ok {
		t.Fatal("Load failed")
	}
	checkSet("mmap", loaded)
}
