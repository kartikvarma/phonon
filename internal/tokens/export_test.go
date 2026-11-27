package tokens

import (
	"context"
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

	if _, err := exp.Export(context.Background(), snap, nil, "VerifyToken", ExportOpts{
		Root:   root,
		Format: "vec",
	}); err == nil {
		t.Fatal("expected error for --format vec before vector-store")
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
