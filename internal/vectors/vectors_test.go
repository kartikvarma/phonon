package vectors

import (
	"crypto/sha256"
	"math"
	"os"
	"path/filepath"
	"testing"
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
		if math.Abs(float64(float32(q[i])*scale-v[i])) > float64(scale) {
			t.Fatalf("int8 %d", i)
		}
	}
}
