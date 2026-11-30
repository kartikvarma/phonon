// Package store holds the in-memory file snapshot and its versioned disk cache.
package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	snapshotVersion = 1
	manifestName    = "manifest.gob"
	payloadName     = "files.gob"
	prevPayloadName = "files.gob.prev"
)

// FileRecord is one listed file. ID 0 is never assigned.
// Lower is the ASCII-folded path and has the same length as Path.
// NameStart is the byte index of the basename inside Path.
type FileRecord struct {
	ID         uint32
	Path       string
	Size       int64
	Mtime      int64
	Hash       []byte
	Trigrammed bool
	Symbolled  bool
	Lower      string
	NameStart  int
}

// Posting lists the files whose folded bytes contain one trigram.
// FileIDs are sorted, unique, and ascending. Postings store no offsets.
type Posting struct {
	Trigram uint32
	FileIDs []uint32
}

// FileGrams is the trigram set for one path. An empty set still marks the file trigrammed.
type FileGrams struct {
	Path  string
	Grams []uint32
}

// Symbol is one name in a file. ID is (uint64(fileId) << 32) | local.
// Local 0 is the file container. Sig is the declaration's first line, cut at 200 runes.
type Symbol struct {
	ID        uint64
	FileID    uint32
	Name      string
	Kind      string
	StartLine int
	EndLine   int
	Sig       string
	SpanKnown bool
}

// Edge connects two symbols. An unresolved edge keeps To at 0 and the raw name in Unresolved.
type Edge struct {
	Kind       string
	From       uint64
	To         uint64
	Confidence string
	Unresolved string
}

// FileSymbols replaces one file's symbols and the edges that leave it.
type FileSymbols struct {
	Path    string
	Symbols []Symbol
	Edges   []Edge
}

// Snapshot is an immutable file list. Readers keep the pointer they received.
type Snapshot struct {
	Phase    string
	Files    []FileRecord
	Postings []Posting
	Symbols  []Symbol
	Edges    []Edge

	base    *MmapBase
	deleted *Bitset
	delta   map[uint32][]uint32
}

// PostingIDs returns the sorted unique file IDs whose folded contents contain gram.
func (s *Snapshot) PostingIDs(gram uint32) []uint32 {
	if s == nil {
		return nil
	}
	if s.base != nil && len(s.Postings) == 0 {
		baseIDs := s.base.LookupPosting(gram)
		if s.deleted != nil && len(baseIDs) > 0 {
			baseIDs = filterSortedIDs(baseIDs, s.deleted)
		}
		return mergeSortedUnique(baseIDs, s.delta[gram])
	}
	i := sort.Search(len(s.Postings), func(n int) bool { return s.Postings[n].Trigram >= gram })
	if i < len(s.Postings) && s.Postings[i].Trigram == gram {
		return capSlice(s.Postings[i].FileIDs)
	}
	return nil
}

// TrigramCount returns the number of trigrams stored by the snapshot (upper bound with overlay).
func (s *Snapshot) TrigramCount() int {
	if s == nil {
		return 0
	}
	if s.base != nil && len(s.Postings) == 0 {
		return int(s.base.triCount) + len(s.delta)
	}
	return len(s.Postings)
}

// Input is a file the indexer wants stored.
type Input struct {
	Path  string
	Size  int64
	Mtime int64
	Hash  []byte
}

// Update is an incremental change. Deleted entries are file ids.
// Grams replaces postings for those paths and marks them trigrammed.
// Symbols replaces symbols and outgoing edges for those paths and marks them symbolled.
// Phase replaces the snapshot phase when it is not empty.
type Update struct {
	Upserts []Input
	Deleted []uint32
	Grams   []FileGrams
	Symbols []FileSymbols
	// ReplaceEdges installs Edges as the whole edge list.
	ReplaceEdges bool
	Edges        []Edge
	Phase        string
}

// Store is the single writer of snapshots. View takes a pointer under a read lock.
type Store struct {
	mu     sync.RWMutex
	snap   *Snapshot
	nextID uint32
	gen    uint64
}

type diskManifest struct {
	Version       int
	PayloadSHA256 []byte
	Phase         string
}

// New returns an empty store in phase walking.
func New() *Store {
	return &Store{snap: emptySnapshot(), nextID: 1}
}

// Close releases any active mmap backing held by the store's current snapshot.
func (s *Store) Close() error {
	s.mu.Lock()
	old := s.snap
	s.snap = emptySnapshot()
	s.nextID = 1
	s.gen++
	s.mu.Unlock()
	return old.base.Close()
}

// View returns the current snapshot pointer. The caller must not modify it.
func (s *Store) View() *Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap
}

// PublishFiles replaces the file list, assigns dense ids from 1 in path order,
// and sets the phase to indexing.
func (s *Store) PublishFiles(files []Input) {
	ordered := uniqueInputs(files)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	recs := make([]FileRecord, len(ordered))
	for i, in := range ordered {
		lower, nameStart := foldPath(in.Path)
		recs[i] = FileRecord{
			ID:        uint32(i + 1),
			Path:      in.Path,
			Size:      in.Size,
			Mtime:     in.Mtime,
			Hash:      cloneBytes(in.Hash),
			Lower:     lower,
			NameStart: nameStart,
		}
	}
	next := &Snapshot{Phase: "indexing", Files: recs}
	s.mu.Lock()
	s.snap = next
	s.nextID = uint32(len(recs) + 1)
	s.gen++
	s.mu.Unlock()
}

// Swap applies an incremental file update. Ids of paths that remain stay put.
// A reader that already called View keeps the previous pointer.
func (s *Store) Swap(update Update) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	prev := s.snap
	dropped := map[uint32]bool{}
	for _, id := range update.Deleted {
		dropped[id] = true
	}
	dropPostings := make(map[uint32]bool, len(dropped)+len(update.Grams))
	for id := range dropped {
		dropPostings[id] = true
	}
	var (
		recs        []FileRecord
		gramBatches []gramBatch
		replaced    map[uint32]bool
		hasPath     func(string) bool
	)
	if len(prev.Files) > 256 && len(update.Deleted) == 0 && len(update.Upserts) <= 32 && len(update.Grams) <= 32 && len(update.Symbols) <= 32 {
		recs, gramBatches, replaced, hasPath = applySmallFileUpdate(prev.Files, update, dropped, dropPostings, &s.nextID)
	} else {
		byPath := make(map[string]FileRecord, len(prev.Files))
		for _, rec := range prev.Files {
			if dropped[rec.ID] {
				continue
			}
			if len(rec.Hash) > 0 {
				rec.Hash = rec.Hash[:len(rec.Hash):len(rec.Hash)]
			}
			byPath[rec.Path] = rec
		}
		for _, in := range update.Upserts {
			lower, nameStart := foldPath(in.Path)
			if rec, ok := byPath[in.Path]; ok {
				if rec.Size != in.Size || !bytes.Equal(rec.Hash, in.Hash) || (in.Mtime != 0 && rec.Mtime != 0 && rec.Mtime != in.Mtime) {
					rec.Size = in.Size
					rec.Hash = cloneBytes(in.Hash)
					rec.Trigrammed = false
					rec.Symbolled = false
					dropped[rec.ID] = true
					dropPostings[rec.ID] = true
				}
				rec.Mtime = in.Mtime
				rec.Lower = lower
				rec.NameStart = nameStart
				byPath[in.Path] = rec
				continue
			}
			byPath[in.Path] = FileRecord{
				ID:        s.nextID,
				Path:      in.Path,
				Size:      in.Size,
				Mtime:     in.Mtime,
				Hash:      cloneBytes(in.Hash),
				Lower:     lower,
				NameStart: nameStart,
			}
			s.nextID++
		}
		gramBatches = make([]gramBatch, 0, len(update.Grams))
		for _, g := range update.Grams {
			rec, ok := byPath[g.Path]
			if !ok {
				continue
			}
			dropPostings[rec.ID] = true
			rec.Trigrammed = true
			byPath[g.Path] = rec
			gramBatches = append(gramBatches, gramBatch{id: rec.ID, grams: uniqueU32(g.Grams)})
		}
		replaced = map[uint32]bool{}
		for _, batch := range update.Symbols {
			rec, ok := byPath[batch.Path]
			if !ok {
				continue
			}
			replaced[rec.ID] = true
			rec.Symbolled = true
			byPath[batch.Path] = rec
		}
		recs = make([]FileRecord, 0, len(byPath))
		for _, rec := range byPath {
			recs = append(recs, rec)
		}
		sort.Slice(recs, func(i, j int) bool { return recs[i].Path < recs[j].Path })
		hasPath = func(p string) bool { _, ok := byPath[p]; return ok }
	}
	if len(gramBatches) > 1 {
		sort.SliceStable(gramBatches, func(i, j int) bool {
			return gramBatches[i].id < gramBatches[j].id
		})
		w := 0
		for i := 0; i < len(gramBatches); i++ {
			if i+1 < len(gramBatches) && gramBatches[i+1].id == gramBatches[i].id {
				continue
			}
			gramBatches[w] = gramBatches[i]
			w++
		}
		gramBatches = gramBatches[:w]
	}
	var (
		nextPostings []Posting
		nextBase     *MmapBase
		nextDeleted  *Bitset
		nextDelta    map[uint32][]uint32
	)
	if prev.base != nil && len(prev.Postings) == 0 {
		nextBase = prev.base
		nextDeleted = prev.deleted.CloneWithMap(dropPostings)
		nextDelta = updateDelta(prev.delta, dropPostings, gramBatches)
	} else {
		hadPrev := len(prev.Postings) > 0
		posts := filterPostings(prev.Postings, dropPostings)
		var touched map[uint32]bool
		if hadPrev && len(gramBatches) > 0 {
			touched = make(map[uint32]bool)
		}
		for _, b := range gramBatches {
			for _, gram := range b.grams {
				posts[gram] = append(posts[gram], b.id)
				if hadPrev {
					touched[gram] = true
				}
			}
		}
		nextPostings = postingList(posts, touched)
	}
	var syms []Symbol
	var edges []Edge
	if len(dropped) == 0 && len(replaced) == 0 && len(update.Symbols) == 0 && !update.ReplaceEdges {
		syms = prev.Symbols[:len(prev.Symbols):len(prev.Symbols)]
		edges = prev.Edges[:len(prev.Edges):len(prev.Edges)]
	} else {
		syms = make([]Symbol, 0, len(prev.Symbols))
		for _, sym := range prev.Symbols {
			if dropped[sym.FileID] || replaced[sym.FileID] {
				continue
			}
			syms = append(syms, sym)
		}
		edges = make([]Edge, 0, len(prev.Edges))
		for _, edge := range prev.Edges {
			from := uint32(edge.From >> 32)
			to := uint32(edge.To >> 32)
			if dropped[from] || replaced[from] {
				continue
			}
			// The other file still names this target. Keep that name so Resolve can rebind it.
			if edge.To != 0 && (dropped[to] || replaced[to]) {
				if edge.Unresolved == "" {
					continue
				}
				edge.To = 0
				edge.Confidence = "inferred"
			}
			edges = append(edges, edge)
		}
		for _, batch := range update.Symbols {
			if !hasPath(batch.Path) {
				continue
			}
			syms = append(syms, batch.Symbols...)
			edges = append(edges, batch.Edges...)
		}
		if update.ReplaceEdges {
			edges = append([]Edge(nil), update.Edges...)
		}
	}
	phase := prev.Phase
	if update.Phase != "" {
		phase = update.Phase
	}
	s.snap = &Snapshot{
		Phase:    phase,
		Files:    recs,
		Postings: nextPostings,
		Symbols:  syms,
		Edges:    edges,
		base:     nextBase,
		deleted:  nextDeleted,
		delta:    nextDelta,
	}
}

// Load reads a version-1 snapshot. A miss clears memory and returns false.
func (s *Store) Load(dir string) bool {
	snap, nextID, ok := readSnapshot(dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	if !ok {
		s.snap = emptySnapshot()
		s.nextID = 1
		return false
	}
	s.snap = snap
	s.nextID = nextID
	return true
}

func ensureSnapshotDir(dir string) error {
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("snapshot dir is a symlink or not a directory")
		}
	} else if !os.IsNotExist(err) {
		return err
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	df := os.NewFile(uintptr(fd), dir)
	if err := df.Chmod(0o700); err != nil {
		df.Close()
		return err
	}
	return df.Close()
}

// Save writes the snapshot payload and manifest to a temporary directory inside dir
// and renames them into place so sibling files like vectors.bin are preserved.
func (s *Store) Save(dir string) error {
	s.mu.RLock()
	view := s.snap
	savedGen := s.gen
	s.mu.RUnlock()

	if err := ensureSnapshotDir(dir); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".snapshot-tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	payloadPath := filepath.Join(tmp, payloadName)
	sum, err := writeBinaryPayload(payloadPath, view)
	if err != nil {
		return err
	}
	if err := writeManifest(tmp, diskManifest{Version: snapshotVersion, PayloadSHA256: sum[:], Phase: view.Phase}); err != nil {
		return err
	}
	dstPayload := filepath.Join(dir, payloadName)
	prevPayload := filepath.Join(dir, prevPayloadName)
	keptPrev, linkedPrev, movedPrev, err := preservePrevPayload(dir, dstPayload, prevPayload)
	if err != nil {
		return err
	}
	if err := os.Rename(payloadPath, dstPayload); err != nil {
		if movedPrev {
			_ = os.Rename(prevPayload, dstPayload)
		} else if linkedPrev {
			_ = os.Remove(prevPayload)
		}
		return err
	}
	if err := syncDir(dir); err != nil {
		if keptPrev || linkedPrev || movedPrev {
			_ = os.Rename(prevPayload, dstPayload)
			_ = syncDir(dir)
		}
		return err
	}
	if err := os.Rename(filepath.Join(tmp, manifestName), filepath.Join(dir, manifestName)); err != nil {
		if keptPrev || linkedPrev || movedPrev {
			_ = os.Rename(prevPayload, dstPayload)
			_ = syncDir(dir)
		}
		return err
	}
	if keptPrev || linkedPrev || movedPrev {
		_ = os.Remove(prevPayload)
	}
	_ = syncDir(dir)
	if (view.base != nil && len(view.Postings) == 0) || view.TrigramCount() > materializeTrigramLimit {
		if newBase, openErr := openMmapBase(filepath.Join(dir, payloadName), sum[:]); openErr == nil {
			s.mu.Lock()
			if s.gen == savedGen && s.snap == view {
				s.snap = &Snapshot{
					Phase:   view.Phase,
					Files:   view.Files,
					Symbols: view.Symbols,
					Edges:   view.Edges,
					base:    newBase,
				}
				s.gen++
			} else {
				_ = newBase.Close()
			}
			s.mu.Unlock()
		}
	}
	return nil
}

func syncDir(dir string) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	err = unix.Fsync(fd)
	if closeErr := unix.Close(fd); err == nil {
		err = closeErr
	}
	return err
}

func readManifest(dir string) (diskManifest, bool) {
	manifestBytes, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return diskManifest{}, false
	}
	var manifest diskManifest
	if err := gob.NewDecoder(bytes.NewReader(manifestBytes)).Decode(&manifest); err != nil {
		return diskManifest{}, false
	}
	if manifest.Version != snapshotVersion || len(manifest.PayloadSHA256) != sha256.Size {
		return diskManifest{}, false
	}
	return manifest, true
}

func fileMatchesSHA256(path string, want []byte) bool {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return bytes.Equal(h.Sum(nil), want)
}

func preservePrevPayload(dir, dstPayload, prevPayload string) (kept, linked, moved bool, err error) {
	if _, statErr := os.Lstat(prevPayload); statErr == nil {
		if m, ok := readManifest(dir); ok && fileMatchesSHA256(dstPayload, m.PayloadSHA256) {
			if rmErr := os.Remove(prevPayload); rmErr != nil {
				return false, false, false, rmErr
			}
		} else {
			// Torn snapshot or unreadable manifest: keep prevPayload intact until the new manifest lands.
			return true, false, false, nil
		}
	} else if !os.IsNotExist(statErr) {
		return false, false, false, statErr
	}
	if _, statErr := os.Lstat(dstPayload); statErr == nil {
		if err := os.Link(dstPayload, prevPayload); err == nil {
			return false, true, false, nil
		} else if err := os.Rename(dstPayload, prevPayload); err == nil {
			return false, false, true, nil
		} else {
			return false, false, false, err
		}
	} else if !os.IsNotExist(statErr) {
		return false, false, false, statErr
	}
	return false, false, false, nil
}

func readSnapshot(dir string) (*Snapshot, uint32, bool) {
	manifest, ok := readManifest(dir)
	if !ok {
		return nil, 1, false
	}
	dstPayload := filepath.Join(dir, payloadName)
	prevPayload := filepath.Join(dir, prevPayloadName)
	base, err := openMmapBase(dstPayload, manifest.PayloadSHA256)
	if err != nil {
		base, err = openMmapBase(prevPayload, manifest.PayloadSHA256)
		if err != nil {
			return nil, 1, false
		}
		if os.Rename(prevPayload, dstPayload) == nil {
			_ = syncDir(dir)
		}
	}
	files, syms, edges, maxID, ok := base.decodeRecords()
	if !ok {
		_ = base.Close()
		return nil, 1, false
	}
	phase := manifest.Phase
	if phase == "" {
		phase = "indexing"
	}
	if base.triCount <= materializeTrigramLimit {
		posts := base.AllPostings()
		_ = base.Close()
		return &Snapshot{Phase: phase, Files: files, Postings: posts, Symbols: syms, Edges: edges}, maxID + 1, true
	}
	return &Snapshot{Phase: phase, Files: files, Symbols: syms, Edges: edges, base: base}, maxID + 1, true
}

func writeManifest(dir string, manifest diskManifest) error {
	if err := ensureSnapshotDir(dir); err != nil {
		return err
	}
	var body bytes.Buffer
	if err := gob.NewEncoder(&body).Encode(manifest); err != nil {
		return err
	}
	return writeFileSync(filepath.Join(dir, manifestName), body.Bytes())
}

func writeFileSync(path string, body []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func filterPostings(prev []Posting, drop map[uint32]bool) map[uint32][]uint32 {
	if len(prev) == 0 {
		return make(map[uint32][]uint32, 1024)
	}
	m := make(map[uint32][]uint32, len(prev))
	if len(drop) == 0 {
		for _, post := range prev {
			ids := post.FileIDs
			if len(ids) > 0 {
				m[post.Trigram] = ids[:len(ids):len(ids)]
			}
		}
		return m
	}
	for _, post := range prev {
		hasDrop := false
		for _, id := range post.FileIDs {
			if drop[id] {
				hasDrop = true
				break
			}
		}
		if !hasDrop {
			ids := post.FileIDs
			if len(ids) > 0 {
				m[post.Trigram] = ids[:len(ids):len(ids)]
			}
			continue
		}
		var kept []uint32
		for _, id := range post.FileIDs {
			if !drop[id] {
				kept = append(kept, id)
			}
		}
		if len(kept) > 0 {
			m[post.Trigram] = kept
		}
	}
	return m
}

func postingList(m map[uint32][]uint32, touched map[uint32]bool) []Posting {
	if len(m) == 0 {
		return nil
	}
	out := make([]Posting, 0, len(m))
	for gram, ids := range m {
		if touched[gram] {
			slices.Sort(ids)
			ids = slices.Compact(ids)
		}
		out = append(out, Posting{Trigram: gram, FileIDs: ids})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Trigram < out[j].Trigram })
	return out
}

func isUniqueSorted(grams []uint32) bool {
	for i := 1; i < len(grams); i++ {
		if grams[i] <= grams[i-1] {
			return false
		}
	}
	return true
}

func uniqueU32(grams []uint32) []uint32 {
	if len(grams) == 0 {
		return nil
	}
	if isUniqueSorted(grams) {
		return grams
	}
	cp := append([]uint32(nil), grams...)
	slices.Sort(cp)
	return slices.Compact(cp)
}

func emptySnapshot() *Snapshot {
	return &Snapshot{Phase: "walking", Files: []FileRecord{}}
}

func uniqueInputs(files []Input) []Input {
	last := make(map[string]int, len(files))
	for i, in := range files {
		last[in.Path] = i
	}
	out := make([]Input, 0, len(last))
	for i, in := range files {
		if last[in.Path] == i {
			out = append(out, in)
		}
	}
	return out
}

func foldPath(path string) (string, int) {
	b := []byte(path)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	nameStart := 0
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			nameStart = i + 1
			break
		}
	}
	return string(b), nameStart
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	return append([]byte(nil), b...)
}
