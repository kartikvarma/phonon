package store

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	return view.PostingIDs(gram)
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

func BenchmarkSwapColdPostings(b *testing.B) {
	const numFiles = 10000
	inputs := make([]Input, numFiles)
	grams := make([]FileGrams, numFiles)
	for i := 0; i < numFiles; i++ {
		p := fmt.Sprintf("pkg/sub%02d/file%04d.go", i%20, i)
		inputs[i] = Input{Path: p, Size: 100, Hash: []byte{1}}
		g := make([]uint32, 64)
		for j := 0; j < 64; j++ {
			g[j] = uint32((i*7 + j*31) % 4096)
		}
		grams[i] = FileGrams{Path: p, Grams: g}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		s := New()
		s.PublishFiles(inputs)
		b.StartTimer()
		s.Swap(Update{Grams: grams, Phase: "symbols"})
	}
}

func TestMmapOverlayEquivalenceAndCompaction(t *testing.T) {
	const numFiles = 12
	inputs := make([]Input, numFiles)
	grams := make([]FileGrams, numFiles-1)
	for i := 0; i < numFiles; i++ {
		p := fmt.Sprintf("pkg/file%02d.go", i)
		var hash []byte
		if i < numFiles-1 {
			hash = bytes.Repeat([]byte{byte(i + 1)}, 32)
		}
		inputs[i] = Input{Path: p, Size: int64(100 + i), Mtime: int64(1000 + i), Hash: hash}
		if i < numFiles-1 {
			// Generate > 4096 distinct trigrams across the base files plus shared trigrams 1, 2, 3.
			g := make([]uint32, 0, 503)
			g = append(g, 1)
			if i%2 == 0 {
				g = append(g, 2)
			}
			if i == 0 || i == 1 {
				g = append(g, 3)
			}
			for j := 0; j < 500; j++ {
				g = append(g, uint32(100+i*500+j))
			}
			grams[i] = FileGrams{Path: p, Grams: g}
		}
	}
	s := New()
	s.PublishFiles(inputs)
	sym0 := Symbol{ID: 1<<32 | 1, FileID: 1, Name: "Foo", Kind: "func", StartLine: 3, EndLine: 5, Sig: "func Foo()", SpanKnown: true}
	s.Swap(Update{
		Grams:   grams,
		Symbols: []FileSymbols{{Path: "pkg/file00.go", Symbols: []Symbol{sym0}, Edges: []Edge{{Kind: "calls", From: sym0.ID, Confidence: "inferred", Unresolved: "Bar"}}}},
		Phase:   "ready",
	})

	dir := filepath.Join(t.TempDir(), "snapshot")
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	loaded := New()
	t.Cleanup(func() { _ = loaded.Close() })
	if !loaded.Load(dir) {
		t.Fatal("load mmap snapshot failed")
	}

	view := loaded.View()
	if view.base == nil || len(view.Postings) != 0 {
		t.Fatalf("expected unmaterialized mmap snapshot, got base=%v len(Postings)=%d", view.base != nil, len(view.Postings))
	}
	if len(view.Files) != numFiles || view.Files[numFiles-1].Hash != nil || view.Files[0].Mtime != 1000 {
		t.Fatalf("files mismatch: %+v", view.Files[numFiles-1])
	}
	if len(view.Symbols) != 1 || !view.Symbols[0].SpanKnown || len(view.Edges) != 1 || view.Edges[0].Unresolved != "Bar" {
		t.Fatalf("symbols/edges mismatch: %+v %+v", view.Symbols, view.Edges)
	}
	if got := view.PostingIDs(3); !slices.Equal(got, []uint32{1, 2}) {
		t.Fatalf("base posting 3 = %v, want [1 2]", got)
	}
	if got := view.PostingIDs(100 + 500 + 7); !slices.Equal(got, []uint32{2}) {
		t.Fatalf("unique posting = %v, want [2]", got)
	}

	// Incremental watch update on top of mmap snapshot:
	// - delete pkg/file01.go (ID 2)
	// - edit pkg/file00.go (ID 1) replacing its trigrams with [2, 99999]
	// - add pkg/new.go (ID numFiles+1) with trigrams [1, 99999]
	before := loaded.View()
	editUp := []Input{
		{Path: "pkg/file00.go", Size: 222, Mtime: 2000, Hash: bytes.Repeat([]byte{99}, 32)},
		{Path: "pkg/new.go", Size: 50, Mtime: 2001, Hash: bytes.Repeat([]byte{88}, 32)},
	}
	editGrams := []FileGrams{
		{Path: "pkg/file00.go", Grams: []uint32{2, 99999}},
		{Path: "pkg/new.go", Grams: []uint32{1, 99999}},
	}
	loaded.Swap(Update{
		Upserts: editUp,
		Deleted: []uint32{2},
		Grams:   editGrams,
	})

	// Previous snapshot stays isolated.
	if got := before.PostingIDs(3); !slices.Equal(got, []uint32{1, 2}) {
		t.Fatalf("before mutated: %v", got)
	}

	after := loaded.View()
	if got := after.PostingIDs(3); len(got) != 0 {
		t.Fatalf("deleted+edited gram 3 still has %v", got)
	}
	if got := after.PostingIDs(100 + 500 + 7); len(got) != 0 {
		t.Fatalf("deleted file01 gram still has %v", got)
	}
	if got := after.PostingIDs(99999); !slices.Equal(got, []uint32{1, numFiles + 1}) {
		t.Fatalf("new gram 99999 = %v, want [1 %d]", got, numFiles+1)
	}
	if got := after.PostingIDs(1); slices.Contains(got, 1) || slices.Contains(got, 2) || !slices.Contains(got, numFiles+1) {
		t.Fatalf("gram 1 after overlay = %v", got)
	}
	if got := after.PostingIDs(2); !slices.Contains(got, 1) {
		t.Fatalf("gram 2 should retain edited file 1: %v", got)
	}

	// Compact via Save and verify persistence into fresh Store.
	if err := loaded.Save(dir); err != nil {
		t.Fatal(err)
	}
	compacted := loaded.View()
	if compacted.deleted != nil || compacted.delta != nil || compacted.base == nil {
		t.Fatalf("expected compacted base after Save, got deleted=%v delta=%d base=%v", compacted.deleted != nil, len(compacted.delta), compacted.base != nil)
	}
	reloaded := New()
	t.Cleanup(func() { _ = reloaded.Close() })
	if !reloaded.Load(dir) {
		t.Fatal("reload compacted snapshot failed")
	}
	for _, g := range []uint32{1, 2, 3, 100 + 500 + 7, 99999, 100 + 2*500 + 3} {
		if !slices.Equal(after.PostingIDs(g), reloaded.View().PostingIDs(g)) {
			t.Fatalf("gram %d mismatch after compact: overlay=%v reloaded=%v", g, after.PostingIDs(g), reloaded.View().PostingIDs(g))
		}
	}
}

func TestMmapRejectsCorruptBinaryHeader(t *testing.T) {
	s := New()
	s.PublishFiles([]Input{{Path: "a.go", Size: 5, Hash: bytes.Repeat([]byte{7}, 32)}})
	dir := filepath.Join(t.TempDir(), "snapshot")
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	payloadPath := filepath.Join(dir, payloadName)
	raw, err := os.ReadFile(payloadPath)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] = 'X' // break magic, then re-sign manifest to test binary validator directly
	if err := os.WriteFile(payloadPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if err := writeManifest(dir, diskManifest{Version: snapshotVersion, PayloadSHA256: sum[:], Phase: "ready"}); err != nil {
		t.Fatal(err)
	}
	if New().Load(dir) {
		t.Fatal("corrupted magic must fail validation")
	}
}

func TestSavePreservesSiblingFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snapshot")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	vecPath := filepath.Join(dir, "vectors.bin")
	want := []byte("PHNVEC\x00\x01sibling-payload")
	if err := os.WriteFile(vecPath, want, 0o600); err != nil {
		t.Fatal(err)
	}
	s := New()
	s.PublishFiles([]Input{{Path: "a.go", Size: 5, Hash: bytes.Repeat([]byte{7}, 32)}})
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(vecPath)
	if err != nil {
		t.Fatalf("vectors.bin missing after Store.Save: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("vectors.bin modified: got %q want %q", got, want)
	}
}

func TestSaveRejectsSymlinkAndUsesPrivateMode(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "snapshot")
	s := New()
	s.PublishFiles([]Input{{Path: "a.go", Size: 5, Hash: bytes.Repeat([]byte{7}, 32)}})
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("snapshot dir mode = %v, want 0700 (err=%v)", info.Mode().Perm(), err)
	}
	for _, name := range []string{payloadName, manifestName} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v, want 0600 (err=%v)", name, info.Mode().Perm(), err)
		}
	}

	target := t.TempDir()
	link := filepath.Join(parent, "snap-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(link); err == nil {
		t.Fatal("Save accepted symlinked snapshot dir")
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 0 {
		t.Fatalf("symlink target mutated: entries=%v err=%v", entries, err)
	}
}

func TestLoadFallsBackToPrevPayloadAndRollsBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snapshot")
	s1 := New()
	s1.PublishFiles([]Input{{Path: "first.go", Size: 10, Hash: bytes.Repeat([]byte{1}, 32)}})
	if err := s1.Save(dir); err != nil {
		t.Fatal(err)
	}
	v1Payload, err := os.ReadFile(filepath.Join(dir, payloadName))
	if err != nil {
		t.Fatal(err)
	}
	v1Manifest, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		t.Fatal(err)
	}

	// Simulate crash between payload rename and manifest rename: files.gob is replaced by
	// a new inode while files.gob.prev still points to the old inode matching manifest.gob.
	if err := os.Link(filepath.Join(dir, payloadName), filepath.Join(dir, prevPayloadName)); err != nil {
		t.Fatal(err)
	}
	badTmp := filepath.Join(dir, ".bad-payload.tmp")
	if err := os.WriteFile(badTmp, []byte("incomplete-new-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(badTmp, filepath.Join(dir, payloadName)); err != nil {
		t.Fatal(err)
	}
	loaded := New()
	if !loaded.Load(dir) {
		t.Fatal("Load failed to fall back to prev payload")
	}
	if files := loaded.View().Files; len(files) != 1 || files[0].Path != "first.go" {
		t.Fatalf("unexpected files from fallback: %+v", files)
	}
	_ = loaded.Close()
	if _, err := os.Lstat(filepath.Join(dir, prevPayloadName)); !os.IsNotExist(err) {
		t.Fatalf("Load did not heal prev payload away (err=%v)", err)
	}
	if healed, err := os.ReadFile(filepath.Join(dir, payloadName)); err != nil || !bytes.Equal(healed, v1Payload) {
		t.Fatalf("Load did not heal files.gob to v1 payload (err=%v)", err)
	}

	// Simulate manifest rename failure by placing a non-empty directory at manifest.gob:
	// Save must fail and roll files.gob back to v1Payload.
	manifestPath := filepath.Join(dir, manifestName)
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(manifestPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifestPath, "keep"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2 := New()
	s2.PublishFiles([]Input{{Path: "second.go", Size: 20, Hash: bytes.Repeat([]byte{2}, 32)}})
	if err := s2.Save(dir); err == nil {
		t.Fatal("Save succeeded despite manifest directory obstruction")
	}
	gotPayload, err := os.ReadFile(filepath.Join(dir, payloadName))
	if err != nil || !bytes.Equal(gotPayload, v1Payload) {
		t.Fatalf("payload was not rolled back after manifest rename failure (err=%v)", err)
	}
	if err := os.RemoveAll(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, v1Manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded := New()
	if !reloaded.Load(dir) || len(reloaded.View().Files) != 1 || reloaded.View().Files[0].Path != "first.go" {
		t.Fatal("Load after rollback failed")
	}
	_ = reloaded.Close()
}

func TestSaveKeepsPrevWhenTornAndManifestFails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snapshot")
	s1 := New()
	s1.PublishFiles([]Input{{Path: "first.go", Size: 10, Hash: bytes.Repeat([]byte{1}, 32)}})
	if err := s1.Save(dir); err != nil {
		t.Fatal(err)
	}
	v1Payload, err := os.ReadFile(filepath.Join(dir, payloadName))
	if err != nil {
		t.Fatal(err)
	}
	v1Manifest, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		t.Fatal(err)
	}

	// Leave a torn state on disk: files.gob has mismatched bytes and files.gob.prev
	// is the sole matching copy for manifest.gob.
	dstPayload := filepath.Join(dir, payloadName)
	prevPayload := filepath.Join(dir, prevPayloadName)
	if err := os.Link(dstPayload, prevPayload); err != nil {
		t.Fatal(err)
	}
	badTmp := filepath.Join(dir, ".bad-payload.tmp")
	if err := os.WriteFile(badTmp, []byte("incomplete-new-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(badTmp, dstPayload); err != nil {
		t.Fatal(err)
	}

	kept, linked, moved, err := preservePrevPayload(dir, dstPayload, prevPayload)
	if err != nil || !kept || linked || moved {
		t.Fatalf("preservePrevPayload = (%v, %v, %v, %v), want (true, false, false, nil)", kept, linked, moved, err)
	}
	if gotPrev, err := os.ReadFile(prevPayload); err != nil || !bytes.Equal(gotPrev, v1Payload) {
		t.Fatalf("prevPayload was overwritten (err=%v)", err)
	}

	// Obstruct manifest.gob while prevPayload is still the sole matching v1 payload,
	// then call Save without Load first.
	manifestPath := filepath.Join(dir, manifestName)
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(manifestPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifestPath, "keep"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2 := New()
	s2.PublishFiles([]Input{{Path: "second.go", Size: 20, Hash: bytes.Repeat([]byte{2}, 32)}})
	if err := s2.Save(dir); err == nil {
		t.Fatal("Save succeeded despite manifest directory obstruction")
	}
	gotPayload, err := os.ReadFile(dstPayload)
	if err != nil || !bytes.Equal(gotPayload, v1Payload) {
		t.Fatalf("Save did not preserve v1 payload from torn prev (err=%v)", err)
	}
	if err := os.RemoveAll(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, v1Manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded := New()
	if !reloaded.Load(dir) || len(reloaded.View().Files) != 1 || reloaded.View().Files[0].Path != "first.go" {
		t.Fatal("Load failed after Save rollback from torn prev")
	}
	_ = reloaded.Close()
}

func BenchmarkIncrementalWatchSwap(b *testing.B) {
	const numFiles = 50000
	inputs := make([]Input, numFiles)
	grams := make([]FileGrams, numFiles)
	for i := 0; i < numFiles; i++ {
		p := fmt.Sprintf("pkg/sub%03d/file%05d.go", i%200, i)
		inputs[i] = Input{Path: p, Size: 100, Mtime: int64(i + 1), Hash: []byte{1}}
		g := make([]uint32, 32)
		for j := 0; j < 32; j++ {
			g[j] = uint32((i*7+j*31)%32768 + 1)
		}
		grams[i] = FileGrams{Path: p, Grams: g}
	}
	s := New()
	s.PublishFiles(inputs)
	s.Swap(Update{Grams: grams, Phase: "ready"})
	dir := filepath.Join(b.TempDir(), "snapshot")
	if err := s.Save(dir); err != nil {
		b.Fatal(err)
	}
	loaded := New()
	b.Cleanup(func() { _ = loaded.Close() })
	if !loaded.Load(dir) {
		b.Fatal("load failed")
	}
	editGrams := make([]uint32, 32)
	for j := 0; j < 32; j++ {
		editGrams[j] = uint32(50000 + j)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		loaded.Swap(Update{
			Upserts: []Input{{Path: "pkg/sub000/file00000.go", Size: int64(200 + i), Mtime: int64(100000 + i), Hash: []byte{byte(i)}}},
			Grams:   []FileGrams{{Path: "pkg/sub000/file00000.go", Grams: editGrams}},
		})
	}
}
