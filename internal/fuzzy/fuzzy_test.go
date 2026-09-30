package fuzzy

import (
	"fmt"
	"strings"
	"testing"

	"context-engine/internal/store"
)

func TestBasenameBeatsDirectoryGaps(t *testing.T) {
	hits := Find(files("a/b/c/abc.go"), "abc", "path", 10)
	if len(hits) != 1 {
		t.Fatalf("hits %d", len(hits))
	}
	if got := hits[0].Positions; len(got) != 3 || got[0] != 6 || got[1] != 7 || got[2] != 8 {
		t.Fatalf("positions %v, want the basename abc", got)
	}
}

func TestCamelCaseBeatsDelimiterPair(t *testing.T) {
	hits := Find(files("f_box/fooBar.go"), "fb", "path", 10)
	if len(hits) != 1 {
		t.Fatalf("hits %d", len(hits))
	}
	if got := hits[0].Positions; len(got) != 2 || got[0] != 6 || got[1] != 9 {
		t.Fatalf("positions %v, want fooBar", got)
	}
}

func TestSpaceSplitsTerms(t *testing.T) {
	list := files("git_status.go", "other.go")
	hits := Find(list, "st git", "path", 10)
	if len(hits) != 1 || hits[0].Path != "git_status.go" {
		t.Fatalf("%+v", hits)
	}
	if got := Find(list, "stgit", "path", 10); len(got) != 0 {
		t.Fatalf("concatenated term matched %+v", got)
	}
}

func TestOneCharacterQueryStaysBounded(t *testing.T) {
	list := make([]store.FileRecord, 0, 4096)
	for i := 0; i < 4095; i++ {
		list = append(list, rec(fmt.Sprintf("dir/a%04d.go", i)))
	}
	list = append(list, rec("a.go"))
	hits := Find(list, "a", "path", 10)
	if len(hits) != 10 {
		t.Fatalf("len %d", len(hits))
	}
	if hits[0].Path != "a.go" {
		t.Fatalf("best %s", hits[0].Path)
	}
}

func TestFoldedIDoesNotShiftIndexes(t *testing.T) {
	path := "İX.go"
	x := strings.IndexByte(path, 'X')
	hits := Find(files(path), "x", "path", 5)
	if len(hits) != 1 {
		t.Fatal("expected a match")
	}
	if len(hits[0].Positions) != 1 || hits[0].Positions[0] != x {
		t.Fatalf("positions %v want %d", hits[0].Positions, x)
	}
	if Find(files(path), "i", "path", 5) != nil {
		t.Fatal("İ must not fold to i")
	}
}

func TestEmptyQueryReturnsPathOrder(t *testing.T) {
	hits := Find(files("b.go", "a.go"), "  ", "path", 1)
	if len(hits) != 1 || hits[0].Path != "a.go" || hits[0].Kind != "path" {
		t.Fatalf("%+v", hits)
	}
}

func TestLimitCapsAt200(t *testing.T) {
	list := make([]store.FileRecord, 250)
	for i := range list {
		list[i] = rec(fmt.Sprintf("p%03d.go", i))
	}
	if got := len(Find(list, "", "path", 0)); got != 50 {
		t.Fatalf("default limit %d", got)
	}
	if got := len(Find(list, "", "path", 500)); got != 200 {
		t.Fatalf("cap %d", got)
	}
}

func TestSymbolScopeHasNoPathHits(t *testing.T) {
	if got := Find(files("abc.go"), "abc", "symbol", 10); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func files(paths ...string) []store.FileRecord {
	out := make([]store.FileRecord, len(paths))
	for i, path := range paths {
		out[i] = rec(path)
	}
	return out
}

func rec(path string) store.FileRecord {
	s := store.New()
	s.PublishFiles([]store.Input{{Path: path, Size: 1, Hash: []byte{1}}})
	return s.View().Files[0]
}
