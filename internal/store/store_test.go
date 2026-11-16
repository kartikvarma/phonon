package store

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestFoldKeepsLengthAndBasename(t *testing.T) {
	path := "café/İndex.GO"
	s := New()
	s.PublishFiles([]Input{{Path: path, Size: 3, Hash: []byte{9}}})
	rec := s.View().Files[0]
	if len(rec.Lower) != len(path) {
		t.Fatalf("len(lower)=%d len(path)=%d", len(rec.Lower), len(path))
	}
	if got := rec.Path[rec.NameStart:]; got != "İndex.GO" {
		t.Fatalf("basename %q", got)
	}
	if got := rec.Lower[rec.NameStart:]; got != "İndex.go" {
		t.Fatalf("folded basename %q", got)
	}
	if rec.ID != 1 {
		t.Fatalf("id %d", rec.ID)
	}
}

func TestPublishAssignsDenseIDsInPathOrder(t *testing.T) {
	s := New()
	s.PublishFiles([]Input{
		{Path: "b.go", Size: 1, Hash: []byte{1}},
		{Path: "a.go", Size: 2, Hash: []byte{2}},
	})
	files := s.View().Files
	if len(files) != 2 || files[0].Path != "a.go" || files[0].ID != 1 || files[1].Path != "b.go" || files[1].ID != 2 {
		t.Fatalf("%+v", files)
	}
	if s.View().Phase != "indexing" {
		t.Fatalf("phase %s", s.View().Phase)
	}
}

func TestSwapKeepsIDAndLeavesOldView(t *testing.T) {
	s := New()
	s.PublishFiles([]Input{
		{Path: "a.go", Size: 1, Hash: []byte{1}},
		{Path: "c.go", Size: 1, Hash: []byte{3}},
	})
	before := s.View()
	s.Swap(Update{
		Upserts: []Input{{Path: "b.go", Size: 4, Hash: []byte{2}}, {Path: "a.go", Size: 9, Hash: []byte{9}}},
		Deleted: []uint32{before.Files[1].ID},
	})
	if len(before.Files) != 2 || before.Files[0].Path != "a.go" || before.Files[0].Size != 1 {
		t.Fatalf("old view changed: %+v", before.Files)
	}
	got := s.View().Files
	if len(got) != 2 || got[0].Path != "a.go" || got[0].ID != 1 || got[0].Hash[0] != 9 || got[1].Path != "b.go" || got[1].ID != 3 {
		t.Fatalf("after swap %+v", got)
	}
}

func TestPostingsRoundTripAndReplaceOnEdit(t *testing.T) {
	s := New()
	s.PublishFiles([]Input{
		{Path: "a.go", Size: 1, Hash: []byte{1}},
		{Path: "b.go", Size: 1, Hash: []byte{2}},
	})
	s.Swap(Update{
		Grams: []FileGrams{
			{Path: "a.go", Grams: []uint32{3, 1, 3}},
			{Path: "b.go", Grams: []uint32{1}},
		},
		Phase: "symbols",
	})
	before := s.View()
	if before.Phase != "symbols" || !before.Files[0].Trigrammed || !before.Files[1].Trigrammed {
		t.Fatalf("%+v", before)
	}
	if got := postingIDs(before, 1); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("trigram 1 ids %v", got)
	}
	if got := postingIDs(before, 3); len(got) != 1 || got[0] != 1 {
		t.Fatalf("trigram 3 ids %v", got)
	}
	s.Swap(Update{
		Upserts: []Input{{Path: "a.go", Size: 4, Hash: []byte{9}}},
		Grams:   []FileGrams{{Path: "a.go", Grams: []uint32{5}}},
	})
	if len(before.Postings) != 2 || len(postingIDs(before, 1)) != 2 {
		t.Fatal("old snapshot postings changed")
	}
	got := s.View()
	if got.Files[0].ID != 1 || !bytes.Equal(got.Files[0].Hash, []byte{9}) || !got.Files[0].Trigrammed {
		t.Fatalf("a.go %+v", got.Files[0])
	}
	if ids := postingIDs(got, 1); len(ids) != 1 || ids[0] != 2 {
		t.Fatalf("trigram 1 after edit %v", ids)
	}
	if ids := postingIDs(got, 5); len(ids) != 1 || ids[0] != 1 {
		t.Fatalf("trigram 5 ids %v", ids)
	}
	if postingIDs(got, 3) != nil {
		t.Fatal("stale trigram 3 remained")
	}
	dir := filepath.Join(t.TempDir(), "snapshot")
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	loaded := New()
	if !loaded.Load(dir) {
		t.Fatal("load failed")
	}
	if loaded.View().Phase != "symbols" || len(postingIDs(loaded.View(), 5)) != 1 {
		t.Fatalf("%+v", loaded.View().Postings)
	}
}

func postingIDs(view *Snapshot, gram uint32) []uint32 {
	for _, post := range view.Postings {
		if post.Trigram == gram {
			return post.FileIDs
		}
	}
	return nil
}

func TestEditKeepsTheCallerName(t *testing.T) {
	s := New()
	s.PublishFiles([]Input{
		{Path: "a.go", Size: 1, Hash: []byte{1}},
		{Path: "b.go", Size: 1, Hash: []byte{2}},
	})
	foo := Symbol{ID: 1<<32 | 1, FileID: 1, Name: "Foo", Kind: "func"}
	bar := Symbol{ID: 2<<32 | 1, FileID: 2, Name: "Bar", Kind: "func"}
	s.Swap(Update{Symbols: []FileSymbols{
		{Path: "a.go", Symbols: []Symbol{foo}, Edges: []Edge{{Kind: "calls", From: foo.ID, To: bar.ID, Confidence: "extracted", Unresolved: "Bar"}}},
		{Path: "b.go", Symbols: []Symbol{bar}},
	}})
	bar2 := Symbol{ID: 2<<32 | 1, FileID: 2, Name: "Bar", Kind: "func"}
	s.Swap(Update{
		Upserts: []Input{{Path: "b.go", Size: 2, Hash: []byte{9}}},
		Symbols: []FileSymbols{{Path: "b.go", Symbols: []Symbol{bar2}}},
	})
	var kept *Edge
	for i, edge := range s.View().Edges {
		if edge.Kind == "calls" && edge.From == foo.ID {
			kept = &s.View().Edges[i]
		}
	}
	if kept == nil || kept.To != 0 || kept.Unresolved != "Bar" || kept.Confidence != "inferred" {
		t.Fatalf("edge %+v", kept)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	s := New()
	s.PublishFiles([]Input{{Path: "a.go", Size: 5, Hash: bytes.Repeat([]byte{7}, 32)}})
	dir := filepath.Join(t.TempDir(), "snapshot")
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	loaded := New()
	if !loaded.Load(dir) {
		t.Fatal("load failed")
	}
	got := loaded.View().Files
	if len(got) != 1 || got[0].Path != "a.go" || got[0].ID != 1 || got[0].Size != 5 || !bytes.Equal(got[0].Hash, bytes.Repeat([]byte{7}, 32)) {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(dir + ".bak"); !os.IsNotExist(err) {
		t.Fatal("backup directory still present")
	}
}

func TestLoadRejectsOtherVersion(t *testing.T) {
	dir := t.TempDir()
	if err := writeManifest(dir, diskManifest{Version: 2}); err != nil {
		t.Fatal(err)
	}
	s := New()
	s.PublishFiles([]Input{{Path: "a.go", Size: 1, Hash: []byte{1}}})
	if s.Load(dir) {
		t.Fatal("version 2 must miss")
	}
	if view := s.View(); view.Phase != "walking" || len(view.Files) != 0 {
		t.Fatalf("memory not cleared: %+v", view)
	}
}

func TestLoadRejectsHashMismatch(t *testing.T) {
	src := New()
	src.PublishFiles([]Input{{Path: "a.go", Size: 1, Hash: []byte{1}}})
	dir := filepath.Join(t.TempDir(), "snapshot")
	if err := src.Save(dir); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(dir, payloadName)
	if err := os.Truncate(payload, 3); err != nil {
		t.Fatal(err)
	}
	if New().Load(dir) {
		t.Fatal("truncated payload must miss")
	}
}

func TestConcurrentViewDuringSwap(t *testing.T) {
	s := New()
	s.PublishFiles([]Input{{Path: "a.go", Size: 1, Hash: []byte{1}}})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			view := s.View()
			if len(view.Files) == 0 {
				t.Error("empty view")
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			s.Swap(Update{Upserts: []Input{{Path: "a.go", Size: int64(i + 1), Hash: []byte{byte(i)}}}})
		}
	}()
	wg.Wait()
}
