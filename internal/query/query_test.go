package query

import (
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
