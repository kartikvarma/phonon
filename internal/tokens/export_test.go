package tokens

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"phonon/internal/store"
	"phonon/internal/symbols"
)

func TestExportKVCacheDeterminismAndSpans(t *testing.T) {
	root, snap := buildPackFixture(t)
	tok := Default()
	exp := &TokenExporter{Tokenizer: tok}

	res1, err := exp.Export(context.Background(), snap, nil, "VerifyToken", ExportOpts{
		Root:   root,
		Format: "ids",
		Budget: 256,
	})
	if err != nil {
		t.Fatalf("Export 1: %v", err)
	}
	if res1.Format != "ids" || res1.Tokenizer != "o200k_base" || !res1.Partial {
		t.Fatalf("meta = %+v", res1)
	}
	if len(res1.IDs) == 0 || len(res1.Spans) == 0 {
		t.Fatalf("expected non-empty IDs and Spans, got %+v", res1)
	}
	if len(res1.IDs) > 256 || res1.TokensUsed != len(res1.IDs) {
		t.Fatalf("budget/used mismatch: len=%d used=%d", len(res1.IDs), res1.TokensUsed)
	}

	// Verify spans cover IDs contiguously and decode cleanly.
	cursor := 0
	for _, sp := range res1.Spans {
		if sp.StartToken != cursor || sp.EndToken <= sp.StartToken || sp.EndToken > len(res1.IDs) {
			t.Fatalf("invalid span %+v at cursor %d", sp, cursor)
		}
		decoded := tok.Decode(res1.IDs[sp.StartToken:sp.EndToken])
		if !strings.Contains(decoded, sp.Path) {
			t.Fatalf("decoded span %q missing path %q", decoded, sp.Path)
		}
		cursor = sp.EndToken
	}
	if cursor != len(res1.IDs) {
		t.Fatalf("spans ended at %d, len(IDs)=%d", cursor, len(res1.IDs))
	}

	// Reversed symbol order in snapshot must produce byte-identical IDs and Spans.
	shuffled := *snap
	shuffled.Symbols = make([]store.Symbol, len(snap.Symbols))
	for i := range snap.Symbols {
		shuffled.Symbols[len(snap.Symbols)-1-i] = snap.Symbols[i]
	}
	res2, err := exp.Export(context.Background(), &shuffled, nil, "VerifyToken", ExportOpts{
		Root:   root,
		Format: "ids",
		Budget: 256,
	})
	if err != nil {
		t.Fatalf("Export 2: %v", err)
	}
	if !reflect.DeepEqual(res1.IDs, res2.IDs) {
		t.Fatalf("IDs not deterministic across snapshot order:\n%v\nvs\n%v", res1.IDs, res2.IDs)
	}
	if !reflect.DeepEqual(res1.Spans, res2.Spans) {
		t.Fatalf("Spans not deterministic:\n%+v\nvs\n%+v", res1.Spans, res2.Spans)
	}

	// Verify tier ordering and chunkHash ordering within each tier.
	for i := 1; i < len(res1.Spans); i++ {
		prev, cur := res1.Spans[i-1], res1.Spans[i]
		if prev.Tier > cur.Tier {
			t.Fatalf("spans not sorted by tier: %+v before %+v", prev, cur)
		}
		if prev.Tier == cur.Tier && prev.ChunkHash > cur.ChunkHash {
			t.Fatalf("spans not sorted by chunkHash within tier %d", cur.Tier)
		}
	}
}

func TestExportFormatValidationAndEmptyQuery(t *testing.T) {
	root, snap := buildPackFixture(t)
	exp := &TokenExporter{Tokenizer: Default()}

	vecEmpty, err := exp.Export(context.Background(), snap, nil, "VerifyToken", ExportOpts{
		Root:   root,
		Format: "vec",
	})
	if err != nil {
		t.Fatalf("empty vec Export error: %v", err)
	}
	if vecEmpty.Format != "vec" || vecEmpty.DType != "fp16" || !vecEmpty.Partial {
		t.Fatalf("empty vec meta = %+v", vecEmpty)
	}
	if !reflect.DeepEqual(vecEmpty.Shape, []uint32{0, 0}) || vecEmpty.Spans == nil || len(vecEmpty.Spans) != 0 {
		t.Fatalf("empty vec shape/spans = %+v", vecEmpty)
	}
	if _, err := exp.Export(context.Background(), snap, nil, "VerifyToken", ExportOpts{
		Root:   root,
		Format: "vec",
		DType:  "bf16",
	}); err == nil {
		t.Fatal("expected error for unsupported dtype")
	}
	if _, err := exp.Export(context.Background(), snap, nil, "VerifyToken", ExportOpts{
		Root:   root,
		Format: "bogus",
	}); err == nil {
		t.Fatal("expected error for unsupported format")
	}

	empty, err := exp.Export(context.Background(), snap, nil, "   ", ExportOpts{Root: root})
	if err != nil {
		t.Fatalf("empty query error: %v", err)
	}
	if empty.IDs == nil || empty.Spans == nil || len(empty.IDs) != 0 || len(empty.Spans) != 0 {
		t.Fatalf("expected non-nil empty slices, got %+v", empty)
	}
}

func TestExportPreservesRankPriorityAndCanonicalHashes(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"a.go": "package p\nfunc TopRanked() int { return 1 }\n",
		"b.go": "package p\nfunc SecondRanked() int { return 2 }\n",
		"c.go": "package p\nfunc ThirdNeighbor() int { return 3 }\n",
	}
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sTop := symbols.ID(1, 1)
	sSec := symbols.ID(2, 1)
	sThird := symbols.ID(3, 1)
	snap := &store.Snapshot{
		Phase: "ready",
		Files: []store.FileRecord{
			{ID: 1, Path: "a.go", Trigrammed: true, Symbolled: true, Hash: []byte{1}},
			{ID: 2, Path: "b.go", Trigrammed: true, Symbolled: true, Hash: []byte{2}},
			{ID: 3, Path: "c.go", Trigrammed: true, Symbolled: true, Hash: []byte{3}},
		},
		Symbols: []store.Symbol{
			{ID: sTop, FileID: 1, Name: "TopRanked", Kind: "func", StartLine: 2, EndLine: 2, Sig: "func TopRanked() int", SpanKnown: true},
			{ID: sSec, FileID: 2, Name: "SecondRanked", Kind: "func", StartLine: 2, EndLine: 2, Sig: "func SecondRanked() int", SpanKnown: true},
			{ID: sThird, FileID: 3, Name: "ThirdNeighbor", Kind: "func", StartLine: 2, EndLine: 2, Sig: "func ThirdNeighbor() int", SpanKnown: true},
		},
		Edges: []store.Edge{
			{Kind: "calls", From: sTop, To: sThird, Confidence: "extracted"},
		},
	}

	tok := Default()
	exp := &TokenExporter{Tokenizer: tok}
	packer := &Packer{Tokenizer: tok}

	// Issue 2: With --focal 100 and a tight budget that fits only 1 framed Tier-1 chunk,
	// TopRanked (highest vector/name score) must be kept even if SecondRanked hashes earlier.
	topFrame := formatFocalChunk("a.go", 2, 2, "func TopRanked() int { return 1 }")
	topCost := len(tok.Encode(topFrame))
	res, err := exp.Export(context.Background(), snap, []VectorHit{
		{SymbolID: sTop, FileID: 1, Score: 1.0},
		{SymbolID: sSec, FileID: 2, Score: 0.4},
	}, "TopRanked", ExportOpts{
		Root:     root,
		Format:   "ids",
		Budget:   topCost + 2,
		FocalPct: 100,
	})
	if err != nil {
		t.Fatalf("Export tight focal: %v", err)
	}
	if len(res.Spans) != 1 || res.Spans[0].SymbolID != sTop {
		t.Fatalf("expected only TopRanked in spans, got %+v", res.Spans)
	}

	// Issue 7: Pack and Export share canonical ChunkHash, and Tier 3 spans have SymbolID == 0.
	packRes := packer.Pack(context.Background(), snap, nil, "TopRanked", PackOpts{
		Root:           root,
		Budget:         60,
		FocalPct:       40,
		FrameForExport: true,
	})
	exportFull, err := exp.Export(context.Background(), snap, nil, "TopRanked", ExportOpts{
		Root:     root,
		Format:   "ids",
		Budget:   60,
		FocalPct: 40,
	})
	if err != nil {
		t.Fatalf("Export full: %v", err)
	}
	packHashes := map[string]bool{}
	for _, f := range packRes.Focal {
		packHashes[f.ChunkHash] = true
	}
	for _, n := range packRes.Neighbors {
		packHashes[n.ChunkHash] = true
	}
	for _, p := range packRes.Peripheral {
		packHashes[p.ChunkHash] = true
	}
	sawTier3 := false
	for _, sp := range exportFull.Spans {
		if !packHashes[sp.ChunkHash] {
			t.Fatalf("export span hash %s not in pack hashes", sp.ChunkHash)
		}
		if sp.Tier == 3 {
			sawTier3 = true
			if sp.SymbolID != 0 {
				t.Fatalf("expected Tier 3 peripheral SymbolID=0, got %d", sp.SymbolID)
			}
		}
	}
	if !sawTier3 {
		t.Fatalf("expected Tier 3 span in %+v", exportFull.Spans)
	}

	// Issue 3: Repeated exports on symmetric files with tight budget are byte-identical.
	symFiles := []store.FileRecord{
		{ID: 1, Path: "a.go", Trigrammed: true, Symbolled: true, Hash: []byte{1}},
		{ID: 2, Path: "b.go", Trigrammed: true, Symbolled: true, Hash: []byte{2}},
		{ID: 3, Path: "c.go", Trigrammed: true, Symbolled: true, Hash: []byte{3}},
	}
	symSnap := &store.Snapshot{
		Phase: "ready",
		Files: symFiles,
		Symbols: []store.Symbol{
			{ID: sTop, FileID: 1, Name: "Shared", Kind: "func", StartLine: 2, EndLine: 2, Sig: "func TopRanked() int", SpanKnown: true},
			{ID: sSec, FileID: 2, Name: "Shared", Kind: "func", StartLine: 2, EndLine: 2, Sig: "func SecondRanked() int", SpanKnown: true},
			{ID: sThird, FileID: 3, Name: "Shared", Kind: "func", StartLine: 2, EndLine: 2, Sig: "func ThirdNeighbor() int", SpanKnown: true},
		},
		Edges: []store.Edge{
			{Kind: "calls", From: sTop, To: sSec, Confidence: "extracted"},
			{Kind: "calls", From: sSec, To: sThird, Confidence: "extracted"},
			{Kind: "calls", From: sThird, To: sTop, Confidence: "extracted"},
		},
	}
	base, err := exp.Export(context.Background(), symSnap, nil, "Shared", ExportOpts{Root: root, Format: "ids", Budget: 35})
	if err != nil {
		t.Fatalf("Export base: %v", err)
	}
	for i := 0; i < 50; i++ {
		got, err := exp.Export(context.Background(), symSnap, nil, "Shared", ExportOpts{Root: root, Format: "ids", Budget: 35})
		if err != nil {
			t.Fatalf("Export run %d: %v", i, err)
		}
		if !reflect.DeepEqual(got.IDs, base.IDs) {
			t.Fatalf("run %d IDs drifted: %v vs %v", i, got.IDs, base.IDs)
		}
	}
}

type fakeVecSource struct {
	dims   int
	chunks []VecChunk
	byHash map[[32]byte]int
}

func newFakeVecSource(dims int, chunks []VecChunk) fakeVecSource {
	byHash := make(map[[32]byte]int, len(chunks))
	for i, ch := range chunks {
		byHash[ch.Hash] = i
	}
	return fakeVecSource{dims: dims, chunks: chunks, byHash: byHash}
}

func (f fakeVecSource) Dims() int { return f.dims }

func (f fakeVecSource) Chunks() []VecChunk { return append([]VecChunk(nil), f.chunks...) }

func (f fakeVecSource) Gather(hashes [][32]byte, dtype string) ([]byte, []float32, error) {
	switch dtype {
	case "fp16":
		out := make([]byte, len(hashes)*f.dims*2)
		for i, h := range hashes {
			if _, ok := f.byHash[h]; !ok {
				return nil, nil, fmt.Errorf("missing %x", h[:4])
			}
			for j := range f.dims {
				out[(i*f.dims+j)*2] = h[j%len(h)]
				out[(i*f.dims+j)*2+1] = 0x3c
			}
		}
		return out, nil, nil
	case "int8":
		out := make([]byte, len(hashes)*f.dims)
		scales := make([]float32, len(hashes))
		for i, h := range hashes {
			if _, ok := f.byHash[h]; !ok {
				return nil, nil, fmt.Errorf("missing %x", h[:4])
			}
			for j := range f.dims {
				out[i*f.dims+j] = h[j%len(h)]
			}
			scales[i] = 0.5
		}
		return out, scales, nil
	default:
		return nil, nil, fmt.Errorf("unsupported dtype: %s", dtype)
	}
}

func TestExportVecFP16Int8BudgetAndDeterminism(t *testing.T) {
	root, snap := buildPackFixture(t)
	const dims = 8
	var chunks []VecChunk
	for _, sym := range snap.Symbols {
		chunks = append(chunks, VecChunk{
			Hash:      sha256.Sum256([]byte(sym.Name)),
			FileID:    sym.FileID,
			SymbolID:  sym.ID,
			StartLine: uint32(sym.StartLine),
			EndLine:   uint32(sym.EndLine),
		})
	}
	set := newFakeVecSource(dims, chunks)
	exp := &TokenExporter{Tokenizer: Default()}

	verifySym := snap.Symbols[0]
	vecHits := []VectorHit{{SymbolID: verifySym.ID, FileID: verifySym.FileID, Score: 0.99}}

	fp16Res, err := exp.Export(context.Background(), snap, vecHits, "VerifyToken", ExportOpts{
		Root:    root,
		Format:  "vec",
		DType:   "fp16",
		Budget:  10,
		Vectors: set,
		Model:   "gemma2",
	})
	if err != nil {
		t.Fatalf("fp16 Export: %v", err)
	}
	n := len(fp16Res.Spans)
	if fp16Res.Partial || fp16Res.Model != "gemma2" || fp16Res.DType != "fp16" {
		t.Fatalf("fp16 meta = %+v", fp16Res)
	}
	if !reflect.DeepEqual(fp16Res.Shape, []uint32{uint32(n), dims}) || n < 3 {
		t.Fatalf("unexpected fp16 shape %v spans=%+v", fp16Res.Shape, fp16Res.Spans)
	}
	if len(fp16Res.Tensor) != n*dims*2 || fp16Res.Scales != nil || fp16Res.TokensUsed != n {
		t.Fatalf("fp16 tensor len=%d scales=%v used=%d", len(fp16Res.Tensor), fp16Res.Scales, fp16Res.TokensUsed)
	}
	for i, sp := range fp16Res.Spans {
		if sp.StartToken != i || sp.EndToken != i+1 || len(sp.ChunkHash) != 64 {
			t.Fatalf("invalid span[%d] = %+v", i, sp)
		}
		if i > 0 {
			prev := fp16Res.Spans[i-1]
			if prev.Tier > sp.Tier || (prev.Tier == sp.Tier && prev.ChunkHash > sp.ChunkHash) {
				t.Fatalf("spans out of deterministic order: %+v then %+v", prev, sp)
			}
		}
	}

	int8Res, err := exp.Export(context.Background(), snap, vecHits, "VerifyToken", ExportOpts{
		Root:    root,
		Format:  "vec",
		DType:   "int8",
		Budget:  10,
		Vectors: set,
		Model:   "gemma2",
	})
	if err != nil {
		t.Fatalf("int8 Export: %v", err)
	}
	if len(int8Res.Tensor) != n*dims || len(int8Res.Scales) != n {
		t.Fatalf("int8 len=%d scales=%d want %d / %d", len(int8Res.Tensor), len(int8Res.Scales), n*dims, n)
	}

	// Tight budgets 1 and 2 respect soft-token budget and keep Tier 1 focal chunk.
	one, err := exp.Export(context.Background(), snap, vecHits, "VerifyToken", ExportOpts{
		Root: root, Format: "vec", Budget: 1, Vectors: set, Model: "gemma2",
	})
	if err != nil || len(one.Spans) != 1 || one.Spans[0].SymbolID != verifySym.ID {
		t.Fatalf("budget=1 got %+v err=%v", one.Spans, err)
	}
	two, err := exp.Export(context.Background(), snap, vecHits, "VerifyToken", ExportOpts{
		Root: root, Format: "vec", Budget: 2, Vectors: set, Model: "gemma2",
	})
	if err != nil || len(two.Spans) != 2 {
		t.Fatalf("budget=2 got %+v err=%v", two.Spans, err)
	}

	// Shuffled snapshot produces identical tensor bytes and spans.
	shuffled := *snap
	shuffled.Symbols = make([]store.Symbol, len(snap.Symbols))
	for i := range snap.Symbols {
		shuffled.Symbols[len(snap.Symbols)-1-i] = snap.Symbols[i]
	}
	again, err := exp.Export(context.Background(), &shuffled, vecHits, "VerifyToken", ExportOpts{
		Root: root, Format: "vec", Budget: 10, Vectors: set, Model: "gemma2",
	})
	if err != nil {
		t.Fatalf("shuffled Export: %v", err)
	}
	if !reflect.DeepEqual(fp16Res.Tensor, again.Tensor) || !reflect.DeepEqual(fp16Res.Spans, again.Spans) {
		t.Fatal("exportVec not deterministic across snapshot symbol order")
	}

	// File-window fallback when symbols lack SpanKnown and vectors have SymbolID == 0.
	winHash := sha256.Sum256([]byte("auth-window"))
	winSet := newFakeVecSource(dims, []VecChunk{{
		Hash: winHash, FileID: 1, SymbolID: 0, StartLine: 1, EndLine: 20,
	}})
	outlineSnap := &store.Snapshot{
		Phase: "ready",
		Files: []store.FileRecord{{ID: 1, Path: "auth.go", Trigrammed: true, Symbolled: true, Hash: []byte{1}}},
		Symbols: []store.Symbol{
			{ID: symbols.ID(1, 0), FileID: 1, Name: "auth.go", Kind: "file", StartLine: 1, EndLine: 20},
			{ID: verifySym.ID, FileID: 1, Name: "VerifyToken", Kind: "func", StartLine: 4, Sig: "func VerifyToken(tok string) bool"},
		},
	}
	winRes, err := exp.Export(context.Background(), outlineSnap, []VectorHit{{SymbolID: 0, FileID: 1, Score: 0.9}}, "VerifyToken", ExportOpts{
		Root: root, Format: "vec", Budget: 4, Vectors: winSet, Model: "gemma2",
	})
	if err != nil {
		t.Fatalf("window Export: %v", err)
	}
	if len(winRes.Spans) != 1 || winRes.Spans[0].ChunkHash != hex.EncodeToString(winHash[:]) || winRes.Partial {
		t.Fatalf("window fallback got %+v", winRes)
	}
}
