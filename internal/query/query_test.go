package query

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureDoesNotFollowStateDirSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	const body = "999\n"
	if err := os.WriteFile(filepath.Join(outside, "daemon.pid"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".phonon")); err != nil {
		t.Fatal(err)
	}
	_, err := Call(root, Request{Op: "status"})
	if err == nil {
		t.Fatal("expected the test binary to refuse spawning a daemon")
	}
	got, err := os.ReadFile(filepath.Join(outside, "daemon.pid"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatalf("pid outside the root changed to %q", got)
	}
}

func TestFormatSearchSemanticEmptyAndFields(t *testing.T) {
	empty := FormatSearch(Response{OK: true, Semantic: true}, false, nil)
	if !strings.Contains(empty, "count: 0") || !strings.Contains(empty, "--semantic") || strings.Contains(empty, "--glob") {
		t.Fatalf("empty semantic\n%s", empty)
	}
	full := FormatSearch(Response{OK: true, Semantic: true, Hits: []Hit{{
		Path: "a.go", Line: 2, Kind: "func", Name: "Alpha", Symbol: 9,
	}}}, true, []string{"symbol"})
	if !strings.Contains(full, "kind,name,symbol") || !strings.Contains(full, "a.go,2,func,Alpha,9") {
		t.Fatalf("fields\n%s", full)
	}
	trigram := FormatSearch(Response{OK: true}, false, nil)
	if strings.Contains(trigram, "--semantic") {
		t.Fatalf("trigram\n%s", trigram)
	}
}

func TestEscapeTOONAndFormatPackQuoting(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "alpha.go", "alpha.go"},
		{"empty", "", `""`},
		{"leadingSpace", " lead", `" lead"`},
		{"trailingSpace", "trail ", `"trail "`},
		{"braces", "func HelperOne() int { return 1 }", `"func HelperOne() int { return 1 }"`},
		{"brackets", "func Foo(xs []int) map[string]int", `"func Foo(xs []int) map[string]int"`},
		{"colonAndHash", "a:b # comment", `"a:b # comment"`},
		{"quoteAndBackslash", `say "hi\there"`, `"say \"hi\\there\""`},
		{"controls", "a\x00b\x07c\x0bd\x1fe\x7ff\n\r\t", `"a\u0000b\u0007c\u000bd\u001fe\u007ff\n\r\t"`},
	}
	for _, tc := range cases {
		got := EscapeTOON(tc.in)
		if got != tc.want {
			t.Errorf("%s: EscapeTOON(%q) = %s, want %s", tc.name, tc.in, got, tc.want)
		}
		for _, bad := range []string{`\a`, `\b`, `\f`, `\v`, `\x`, `""` + `""`} {
			if strings.Contains(got, bad) && tc.in != "" {
				t.Errorf("%s: illegal escape %q in %s", tc.name, bad, got)
			}
		}
	}

	resp := Response{
		OK:     true,
		Status: Status{Phase: "ready", Message: "Index ready."},
		Pack: &PackResult{
			TokensUsed: 10,
			Budget:     100,
			Tokenizer:  "o200k_base",
			Tier1:      1,
			Tier2:      1,
			Focal: []PackFocal{
				{
					Path:   "a.go",
					Line:   1,
					Kind:   "func",
					Name:   "HelperOne",
					Tokens: 8,
					Code:   "func HelperOne() int { return \"ok\" }",
				},
			},
			Neighbors: []PackNeighbor{
				{
					Path: "b.go",
					Line: 2,
					Kind: "func",
					Sig:  `func Foo(xs []int) string { return "x" }`,
				},
			},
		},
	}
	toon := FormatPack(resp, nil)
	if !strings.Contains(toon, `"func HelperOne() int { return \"ok\" }"`) {
		t.Fatalf("focal one-line body with braces/quotes not TOON-quoted:\n%s", toon)
	}
	if !strings.Contains(toon, `"func Foo(xs []int) string { return \"x\" }"`) {
		t.Fatalf("neighbor []int/{} sig not TOON-quoted:\n%s", toon)
	}
	if strings.Contains(toon, `""ok""`) {
		t.Fatalf("found CSV double-quote instead of TOON escape:\n%s", toon)
	}
}

func TestFormatTokensVecInlineAndSpilled(t *testing.T) {
	inline := FormatTokens(Response{
		OK:     true,
		Status: Status{Phase: "ready", Message: "Index ready."},
		Tokens: &TokensResult{
			Format:     "vec",
			Model:      "gemma2",
			DType:      "fp16",
			Shape:      []uint32{1, 2},
			Budget:     16,
			TokensUsed: 1,
			Spans: []TokenSpan{{
				Tier: 1, SymbolID: 7, Path: "a.go", StartLine: 2, EndLine: 5, ChunkHash: "abcd",
			}},
			Tensor: []byte{1, 2, 3, 4},
		},
	})
	for _, want := range []string{
		"format: vec", "model: gemma2", "dtype: fp16", "shape[2]: 1,2",
		"tokens: 1/16", "spans[1]{tier,symbolId,path,startLine,endLine,chunkHash}:",
		"1,7,a.go,2,5,abcd", "tensorBytes: 4", "tensor: AQIDBA==",
	} {
		if !strings.Contains(inline, want) {
			t.Fatalf("inline vec TOON missing %q:\n%s", want, inline)
		}
	}

	spilled := FormatTokens(Response{
		OK:     true,
		Status: Status{Phase: "ready", Message: "Index ready."},
		Tokens: &TokensResult{
			Format:     "vec",
			Model:      "gemma2",
			DType:      "int8",
			Shape:      []uint32{1, 2},
			Budget:     16,
			TokensUsed: 1,
			Spans:      []TokenSpan{{Tier: 1, SymbolID: 7, Path: "a.go", StartLine: 2, EndLine: 5, ChunkHash: "abcd"}},
			Scales:     []float32{0.25},
			TensorPath: "/tmp/repo/.phonon/tmp/vec-1234.bin",
		},
	})
	for _, want := range []string{
		"dtype: int8", "scales[1]: 0.25", "tensorPath: /tmp/repo/.phonon/tmp/vec-1234.bin",
	} {
		if !strings.Contains(spilled, want) {
			t.Fatalf("spilled vec TOON missing %q:\n%s", want, spilled)
		}
	}
	if strings.Contains(spilled, "tensorBytes:") || strings.Contains(spilled, "\ntensor:") {
		t.Fatalf("spilled vec TOON should omit inline tensor fields:\n%s", spilled)
	}

	empty := FormatTokens(Response{
		OK:      true,
		Partial: true,
		Status:  Status{Phase: "ready", Message: "Index ready."},
		Tokens: &TokensResult{
			Format: "vec",
			DType:  "fp16",
			Shape:  []uint32{0, 0},
			Budget: 2048,
		},
	})
	for _, want := range []string{"partial: true", "shape[2]: 0,0", "spans[0]:", "tensorBytes: 0"} {
		if !strings.Contains(empty, want) {
			t.Fatalf("empty vec TOON missing %q:\n%s", want, empty)
		}
	}

	rawIDs, err := json.Marshal(TokensResult{
		Format:    "ids",
		Tokenizer: "o200k_base",
		IDs:       []uint32{},
		Spans:     []TokenSpan{},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"tokenizer":"o200k_base"`, `"ids":[]`} {
		if !strings.Contains(string(rawIDs), want) {
			t.Fatalf("empty ids JSON missing %q: %s", want, rawIDs)
		}
	}
}
