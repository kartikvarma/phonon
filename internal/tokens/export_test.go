package tokens

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"phonon/internal/store"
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
