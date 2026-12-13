package vectors

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"phonon/internal/embed"
	"phonon/internal/store"
)

func words(s string) int { return len(strings.Fields(s)) }

func TestChunks(t *testing.T) {
	spec, err := embed.Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	src := []byte("package a\n\nfunc A() {\n\treturn\n}\n\nvar x = 1\n")
	syms := []store.Symbol{
		{ID: 1, FileID: 7, Name: "a.go", Kind: "file", StartLine: 1, EndLine: 7, SpanKnown: true},
		{ID: 2, FileID: 7, Name: "A", Kind: "func", StartLine: 3, EndLine: 5, SpanKnown: true},
		{ID: 3, FileID: 7, Name: "x", Kind: "var", StartLine: 7, EndLine: 7, SpanKnown: true},
	}
	got := Chunks(spec, 7, "a.go", src, syms, words)
	if len(got) != 1 {
		t.Fatalf("chunks = %+v", got)
	}
	c := got[0]
	wantText := spec.FormatDoc("a.go", "A", "func A() {\n\treturn\n}")
	if c.Text != wantText || c.SymbolID != 2 || c.FileID != 7 || c.StartLine != 3 || c.EndLine != 5 {
		t.Fatalf("chunk = %+v", c)
	}
	if c.Hash != sha256.Sum256([]byte(spec.ID+"\x00"+wantText)) || c.Tokens != words(wantText) {
		t.Fatalf("hash or tokens wrong: %+v", c)
	}
	if again := Chunks(spec, 7, "a.go", src, syms, words); again[0] != c {
		t.Fatal("chunks not deterministic")
	}
}

func TestChunksSplitsOversizedSymbol(t *testing.T) {
	spec, _ := embed.Lookup("gemma2")
	spec.MaxTokens = 60
	var b strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "w%d a b c d e f g h\n", i) // 9 words per line
	}
	syms := []store.Symbol{{ID: 9, FileID: 1, Name: "Big", Kind: "func", StartLine: 1, EndLine: 40, SpanKnown: true}}
	got := Chunks(spec, 1, "big.go", []byte(b.String()), syms, words)
	if len(got) < 2 {
		t.Fatalf("want several windows, got %d", len(got))
	}
	if got[0].StartLine != 1 || got[len(got)-1].EndLine != 40 {
		t.Fatalf("windows do not cover the symbol: %+v", got)
	}
	for i, c := range got {
		if c.Tokens > spec.MaxTokens || c.SymbolID != 9 {
			t.Fatalf("window %d = %+v", i, c)
		}
		if i == 0 {
			continue
		}
		prev := got[i-1]
		overlap := prev.EndLine - c.StartLine + 1
		if overlap*9 < 32 || c.StartLine <= prev.StartLine {
			t.Fatalf("window %d overlap %d lines: prev %+v cur %+v", i, overlap, prev, c)
		}
	}
}

func TestChunksLineWindows(t *testing.T) {
	spec, _ := embed.Lookup("qwen3")
	var b strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	syms := []store.Symbol{{ID: 1, FileID: 2, Name: "notes", Kind: "func", StartLine: 1, EndLine: 1, SpanKnown: false}}
	got := Chunks(spec, 2, "notes.txt", []byte(b.String()), syms, words)
	want := [][2]int{{1, 128}, {113, 240}, {225, 300}}
	if len(got) != len(want) {
		t.Fatalf("windows = %+v", got)
	}
	for i, w := range want {
		if got[i].StartLine != w[0] || got[i].EndLine != w[1] || got[i].SymbolID != 0 {
			t.Fatalf("window %d = %+v, want %v", i, got[i], w)
		}
	}
	lines := strings.Split(b.String(), "\n")
	if got[2].Text != strings.Join(lines[224:300], "\n") {
		t.Fatalf("qwen3 window text = %q", got[2].Text)
	}
	if Chunks(spec, 3, "empty.txt", nil, nil, words) != nil {
		t.Fatal("empty file should have no chunks")
	}
}
