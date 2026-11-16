package search

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"context-engine/internal/store"
	"context-engine/internal/symbols"
)

func TestTrigramsAreFoldedOverlappingWindows(t *testing.T) {
	got := Trigrams([]byte("aBcD"))
	want := []uint32{pack('a', 'b', 'c'), pack('b', 'c', 'd')}
	if len(got) != len(want) {
		t.Fatalf("trigrams %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("trigram %d = %x, want %x", i, got[i], want[i])
		}
	}
}

func TestDiscontiguousTrigramsAreNotHits(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "split.txt", "abc bcd cde\n")
	writeFile(t, root, "whole.txt", "xxabcdeyy\n")
	view := indexed(t, root, "split.txt", "whole.txt")
	res, err := Search(context.Background(), root, view, Opts{Query: "abcde"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Scanned {
		t.Fatal("a 5-byte literal must use postings")
	}
	if len(res.Hits) != 1 || res.Hits[0].Path != "whole.txt" || res.Hits[0].Line != 1 {
		t.Fatalf("%+v", res.Hits)
	}
	if res.Hits[0].Mid != "abcde" {
		t.Fatalf("mid %q", res.Hits[0].Mid)
	}
}

func TestCaseInsensitivePreservesMatchCase(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "var foo = 1\n")
	view := indexed(t, root, "a.go")
	res, err := Search(context.Background(), root, view, Opts{Query: "Foo"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Mid != "foo" || res.Hits[0].Def {
		t.Fatalf("%+v", res.Hits)
	}
}

func TestShortLiteralScans(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "ab\n")
	writeFile(t, root, "b.go", "zz\n")
	view := indexed(t, root, "a.go", "b.go")
	res, err := Search(context.Background(), root, view, Opts{Query: "ab"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Scanned {
		t.Fatal("a 2-byte query must scan")
	}
	if len(res.Hits) != 1 || res.Hits[0].Path != "a.go" || res.Hits[0].Line != 1 {
		t.Fatalf("%+v", res.Hits)
	}
}

func TestRegexRequiredLiteralSkipsOtherFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "nope.go", "hello\n")
	writeFile(t, root, "yes.go", "hmac9\n")
	view := indexed(t, root, "nope.go", "yes.go")
	res, err := Search(context.Background(), root, view, Opts{Query: `hmac[0-9]+`, Regex: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Scanned {
		t.Fatal("hmac is a required literal")
	}
	if len(res.Hits) != 1 || res.Hits[0].Path != "yes.go" || res.Hits[0].Mid != "hmac9" {
		t.Fatalf("%+v", res.Hits)
	}
	open, err := Search(context.Background(), root, view, Opts{Query: `a|b`, Regex: true})
	if err != nil {
		t.Fatal(err)
	}
	if !open.Scanned {
		t.Fatal("a regex with no 3-byte literal must scan")
	}
}

func TestInvalidRegexDoesNotScan(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "abc\n")
	view := indexed(t, root, "a.go")
	_, err := Search(context.Background(), root, view, Opts{Query: `(`, Regex: true})
	if err == nil {
		t.Fatal("expected invalid pattern")
	}
	if _, ok := err.(*InvalidQuery); !ok {
		t.Fatalf("%T %v", err, err)
	}
}

func TestSnippetStaysInsideRuneBudget(t *testing.T) {
	line := "   " + string(bytes.Repeat([]byte("x"), 40)) + "MATCH" + string(bytes.Repeat([]byte("y"), 300))
	pre, mid, post, _ := snippet(line, 43, 48)
	if !utf8.ValidString(pre) || !utf8.ValidString(mid) || !utf8.ValidString(post) {
		t.Fatal("snippet split a rune")
	}
	total := utf8.RuneCountInString(pre) + utf8.RuneCountInString(mid) + utf8.RuneCountInString(post)
	if total > 240 {
		t.Fatalf("snippet runes = %d", total)
	}
	if mid != "MATCH" {
		t.Fatalf("mid %q", mid)
	}
	if pre == "" || post == "" {
		t.Fatalf("pre %q post %q", pre, post)
	}
}

func TestBasenameRanksAheadOfEarlierPath(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "aaa/mention.go", "name\n")
	writeFile(t, root, "zzz/name.go", "name\n")
	view := indexed(t, root, "aaa/mention.go", "zzz/name.go")
	res, err := Search(context.Background(), root, view, Opts{Query: "name"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 2 || res.Hits[0].Path != "zzz/name.go" {
		t.Fatalf("%+v", res.Hits)
	}
}

func TestEmptyQueryIsEmptySuccess(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "abc\n")
	view := indexed(t, root, "a.go")
	res, err := Search(context.Background(), root, view, Opts{Query: "  "})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 0 || res.Scanned || res.Truncated {
		t.Fatalf("%+v", res)
	}
}

func TestWordMatchDoesNotHitPrefix(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "catalog\ncat\n")
	view := indexed(t, root, "a.go")
	res, err := Search(context.Background(), root, view, Opts{Query: "cat", Word: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Line != 2 {
		t.Fatalf("%+v", res.Hits)
	}
}

func TestDefiningLineRanksFirst(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "package a\n\nfunc Foo() {}\nvar x = Foo()\n")
	view := indexed(t, root, "a.go")
	file := view.Files[0]
	view.Files[0].Symbolled = true
	view.Symbols = []store.Symbol{{
		ID: symbols.ID(file.ID, 1), FileID: file.ID, Name: "Foo", Kind: "func",
		StartLine: 3, EndLine: 4, SpanKnown: true,
	}}
	res, err := Search(context.Background(), root, view, Opts{Query: "Foo", Symbols: view.Symbols})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) < 2 || !res.Hits[0].Def || res.Hits[0].Line != 3 || res.Hits[1].Def {
		t.Fatalf("%+v", res.Hits)
	}
	if res.Hits[0].SymbolID != symbols.ID(file.ID, 1) || res.Hits[1].SymbolID != symbols.ID(file.ID, 1) {
		t.Fatalf("symbol ids %+v", res.Hits)
	}
}

func TestGlobAndDotDot(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "abc\n")
	writeFile(t, root, "a.txt", "abc\n")
	view := indexed(t, root, "a.go", "a.txt")
	res, err := Search(context.Background(), root, view, Opts{Query: "abc", Glob: "*.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Path != "a.go" {
		t.Fatalf("%+v", res.Hits)
	}
	_, err = Search(context.Background(), root, view, Opts{Query: "abc", Glob: "../x"})
	if _, ok := err.(*InvalidQuery); !ok {
		t.Fatalf("%v", err)
	}
}

func indexed(t *testing.T, root string, paths ...string) *store.Snapshot {
	t.Helper()
	s := store.New()
	inputs := make([]store.Input, len(paths))
	grams := make([]store.FileGrams, len(paths))
	for i, rel := range paths {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		inputs[i] = store.Input{Path: rel, Size: int64(len(body)), Hash: []byte{byte(i + 1)}}
		grams[i] = store.FileGrams{Path: rel, Grams: Trigrams(body)}
	}
	s.PublishFiles(inputs)
	s.Swap(store.Update{Grams: grams, Phase: "symbols"})
	return s.View()
}

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkTrigrams(b *testing.B) {
	sample := []byte(strings.Repeat("func HandleRequest(ctx context.Context, req *Request) error { return nil }\n", 500))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Trigrams(sample)
	}
}

func TestConfirmBytesFastRejectZeroAllocs(t *testing.T) {
	body := []byte(strings.Repeat("abx xcd abc bcd\n", 200))
	hay := make([]byte, len(body))
	copy(hay, body)
	foldBytes(hay)
	file := store.FileRecord{ID: 1, Path: "a.go"}
	opts := Opts{Query: "abcd", MaxPerFile: 50}
	needle := []byte("abcd")

	allocs := testing.AllocsPerRun(20, func() {
		hits := confirmBytes(file, body, hay, opts, needle, nil)
		if len(hits) != 0 {
			t.Fatalf("unexpected hits: %+v", hits)
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs on fast reject, got %v", allocs)
	}

	root := t.TempDir()
	writeFile(t, root, "fp.go", string(body))
	writeFile(t, root, "hit.go", "package a\nvar x = abcd\n")
	view := indexed(t, root, "fp.go", "hit.go")
	res, err := Search(context.Background(), root, view, Opts{Query: "abcd"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Path != "hit.go" {
		t.Fatalf("got %+v", res.Hits)
	}
}

func BenchmarkConfirmBytesFastReject(b *testing.B) {
	body := []byte(strings.Repeat("abx xcd abc bcd\n", 500))
	hay := make([]byte, len(body))
	copy(hay, body)
	foldBytes(hay)
	file := store.FileRecord{ID: 1, Path: "a.go"}
	opts := Opts{Query: "abcd", MaxPerFile: 50}
	needle := []byte("abcd")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if hits := confirmBytes(file, body, hay, opts, needle, nil); len(hits) != 0 {
			b.Fatal(hits)
		}
	}
}
