// Package store holds the in-memory file snapshot and its versioned disk cache.
package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

const (
	snapshotVersion = 1
	manifestName    = "manifest.gob"
	payloadName     = "files.gob"
)

// FileRecord is one listed file. ID 0 is never assigned.
// Lower is the ASCII-folded path and has the same length as Path.
// NameStart is the byte index of the basename inside Path.
type FileRecord struct {
	ID         uint32
	Path       string
	Size       int64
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
}

// Input is a file the indexer wants stored.
type Input struct {
	Path string
	Size int64
	Hash []byte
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
}

type diskManifest struct {
	Version       int
	PayloadSHA256 []byte
	Phase         string
}

type diskFile struct {
	ID         uint32
	Path       string
	Size       int64
	Hash       []byte
	Trigrammed bool
	Symbolled  bool
	Lower      string
	NameStart  int
}

type diskPayload struct {
	Files    []diskFile
	Symbols  []diskSymbol
	Edges    []diskEdge
	Postings []diskPosting
}

type diskSymbol struct {
	ID        uint64
	FileID    uint32
	Name      string
	Kind      string
	StartLine int
	EndLine   int
	Sig       string
	SpanKnown bool
}

type diskEdge struct {
	Kind       string
	From       uint64
	To         uint64
	Confidence string
	Unresolved string
}

type diskPosting struct {
	Trigram uint32
	FileIDs []uint32
}

// New returns an empty store in phase walking.
func New() *Store {
	return &Store{snap: emptySnapshot(), nextID: 1}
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
			Hash:      cloneBytes(in.Hash),
			Lower:     lower,
			NameStart: nameStart,
		}
	}
	next := &Snapshot{Phase: "indexing", Files: recs}
	s.mu.Lock()
	s.snap = next
	s.nextID = uint32(len(recs) + 1)
	s.mu.Unlock()
}

// Swap applies an incremental file update. Ids of paths that remain stay put.
// A reader that already called View keeps the previous pointer.
func (s *Store) Swap(update Update) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.snap
	dropped := map[uint32]bool{}
	for _, id := range update.Deleted {
		dropped[id] = true
	}
	byPath := make(map[string]FileRecord, len(prev.Files))
	for _, rec := range prev.Files {
		if dropped[rec.ID] {
			continue
		}
		rec.Hash = cloneBytes(rec.Hash)
		byPath[rec.Path] = rec
	}
	for _, in := range update.Upserts {
		lower, nameStart := foldPath(in.Path)
		if rec, ok := byPath[in.Path]; ok {
			if rec.Size != in.Size || !bytes.Equal(rec.Hash, in.Hash) {
				rec.Size = in.Size
				rec.Hash = cloneBytes(in.Hash)
				rec.Trigrammed = false
				rec.Symbolled = false
				dropped[rec.ID] = true
			}
			rec.Lower = lower
			rec.NameStart = nameStart
			byPath[in.Path] = rec
			continue
		}
		byPath[in.Path] = FileRecord{
			ID:        s.nextID,
			Path:      in.Path,
			Size:      in.Size,
			Hash:      cloneBytes(in.Hash),
			Lower:     lower,
			NameStart: nameStart,
		}
		s.nextID++
	}
	posts := postingSet(prev.Postings)
	for id := range dropped {
		dropFile(posts, id)
	}
	for _, g := range update.Grams {
		rec, ok := byPath[g.Path]
		if !ok {
			continue
		}
		dropFile(posts, rec.ID)
		for _, gram := range uniqueU32(g.Grams) {
			addFile(posts, gram, rec.ID)
		}
		rec.Trigrammed = true
		byPath[g.Path] = rec
	}
	replaced := map[uint32]bool{}
	for _, batch := range update.Symbols {
		rec, ok := byPath[batch.Path]
		if !ok {
			continue
		}
		replaced[rec.ID] = true
		rec.Symbolled = true
		byPath[batch.Path] = rec
	}
	recs := make([]FileRecord, 0, len(byPath))
	for _, rec := range byPath {
		recs = append(recs, rec)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Path < recs[j].Path })
	syms := make([]Symbol, 0, len(prev.Symbols))
	for _, sym := range prev.Symbols {
		if dropped[sym.FileID] || replaced[sym.FileID] {
			continue
		}
		syms = append(syms, sym)
	}
	edges := make([]Edge, 0, len(prev.Edges))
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
		if _, ok := byPath[batch.Path]; !ok {
			continue
		}
		syms = append(syms, batch.Symbols...)
		edges = append(edges, batch.Edges...)
	}
	if update.ReplaceEdges {
		edges = append([]Edge(nil), update.Edges...)
	}
	phase := prev.Phase
	if update.Phase != "" {
		phase = update.Phase
	}
	s.snap = &Snapshot{Phase: phase, Files: recs, Postings: postingList(posts), Symbols: syms, Edges: edges}
}

// Load reads a version-1 snapshot. A miss clears memory and returns false.
func (s *Store) Load(dir string) bool {
	snap, nextID, ok := readSnapshot(dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok {
		s.snap = emptySnapshot()
		s.nextID = 1
		return false
	}
	s.snap = snap
	s.nextID = nextID
	return true
}

// Save writes the snapshot to a temporary directory and renames it into dir.
func (s *Store) Save(dir string) error {
	view := s.View()
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".snapshot-tmp-")
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			os.RemoveAll(tmp)
		}
	}()
	payload := diskPayload{
		Files:    make([]diskFile, len(view.Files)),
		Postings: make([]diskPosting, len(view.Postings)),
		Symbols:  make([]diskSymbol, len(view.Symbols)),
		Edges:    make([]diskEdge, len(view.Edges)),
	}
	for i, rec := range view.Files {
		payload.Files[i] = diskFile{
			ID: rec.ID, Path: rec.Path, Size: rec.Size, Hash: cloneBytes(rec.Hash),
			Trigrammed: rec.Trigrammed, Symbolled: rec.Symbolled,
			Lower: rec.Lower, NameStart: rec.NameStart,
		}
	}
	for i, post := range view.Postings {
		payload.Postings[i] = diskPosting{Trigram: post.Trigram, FileIDs: append([]uint32(nil), post.FileIDs...)}
	}
	for i, sym := range view.Symbols {
		payload.Symbols[i] = diskSymbol{
			ID: sym.ID, FileID: sym.FileID, Name: sym.Name, Kind: sym.Kind,
			StartLine: sym.StartLine, EndLine: sym.EndLine, Sig: sym.Sig, SpanKnown: sym.SpanKnown,
		}
	}
	for i, edge := range view.Edges {
		payload.Edges[i] = diskEdge{
			Kind: edge.Kind, From: edge.From, To: edge.To,
			Confidence: edge.Confidence, Unresolved: edge.Unresolved,
		}
	}
	var body bytes.Buffer
	if err := gob.NewEncoder(&body).Encode(payload); err != nil {
		return err
	}
	sum := sha256.Sum256(body.Bytes())
	if err := writeFileSync(filepath.Join(tmp, payloadName), body.Bytes()); err != nil {
		return err
	}
	if err := writeManifest(tmp, diskManifest{Version: snapshotVersion, PayloadSHA256: sum[:], Phase: view.Phase}); err != nil {
		return err
	}
	bak := dir + ".bak"
	if err := os.RemoveAll(bak); err != nil {
		return err
	}
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, bak); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		if _, statErr := os.Stat(bak); statErr == nil {
			os.Rename(bak, dir)
		}
		return err
	}
	committed = true
	return os.RemoveAll(bak)
}

func readSnapshot(dir string) (*Snapshot, uint32, bool) {
	manifestBytes, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return nil, 1, false
	}
	var manifest diskManifest
	if err := gob.NewDecoder(bytes.NewReader(manifestBytes)).Decode(&manifest); err != nil {
		return nil, 1, false
	}
	if manifest.Version != snapshotVersion {
		return nil, 1, false
	}
	payloadBytes, err := os.ReadFile(filepath.Join(dir, payloadName))
	if err != nil {
		return nil, 1, false
	}
	sum := sha256.Sum256(payloadBytes)
	if !bytes.Equal(sum[:], manifest.PayloadSHA256) {
		return nil, 1, false
	}
	var payload diskPayload
	if err := gob.NewDecoder(bytes.NewReader(payloadBytes)).Decode(&payload); err != nil {
		return nil, 1, false
	}
	files := make([]FileRecord, len(payload.Files))
	var maxID uint32
	for i, rec := range payload.Files {
		files[i] = FileRecord{
			ID: rec.ID, Path: rec.Path, Size: rec.Size, Hash: cloneBytes(rec.Hash),
			Trigrammed: rec.Trigrammed, Symbolled: rec.Symbolled,
			Lower: rec.Lower, NameStart: rec.NameStart,
		}
		if rec.ID > maxID {
			maxID = rec.ID
		}
	}
	phase := manifest.Phase
	if phase == "" {
		phase = "indexing"
	}
	posts := make([]Posting, len(payload.Postings))
	for i, post := range payload.Postings {
		posts[i] = Posting{Trigram: post.Trigram, FileIDs: append([]uint32(nil), post.FileIDs...)}
	}
	syms := make([]Symbol, len(payload.Symbols))
	for i, sym := range payload.Symbols {
		syms[i] = Symbol{
			ID: sym.ID, FileID: sym.FileID, Name: sym.Name, Kind: sym.Kind,
			StartLine: sym.StartLine, EndLine: sym.EndLine, Sig: sym.Sig, SpanKnown: sym.SpanKnown,
		}
	}
	edges := make([]Edge, len(payload.Edges))
	for i, edge := range payload.Edges {
		edges[i] = Edge{
			Kind: edge.Kind, From: edge.From, To: edge.To,
			Confidence: edge.Confidence, Unresolved: edge.Unresolved,
		}
	}
	return &Snapshot{Phase: phase, Files: files, Postings: posts, Symbols: syms, Edges: edges}, maxID + 1, true
}

func writeManifest(dir string, manifest diskManifest) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var body bytes.Buffer
	if err := gob.NewEncoder(&body).Encode(manifest); err != nil {
		return err
	}
	return writeFileSync(filepath.Join(dir, manifestName), body.Bytes())
}

func writeFileSync(path string, body []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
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

func postingSet(postings []Posting) map[uint32][]uint32 {
	m := make(map[uint32][]uint32, len(postings))
	for _, post := range postings {
		m[post.Trigram] = append([]uint32(nil), post.FileIDs...)
	}
	return m
}

func dropFile(m map[uint32][]uint32, id uint32) {
	for gram, ids := range m {
		kept := make([]uint32, 0, len(ids))
		for _, cur := range ids {
			if cur != id {
				kept = append(kept, cur)
			}
		}
		if len(kept) == 0 {
			delete(m, gram)
			continue
		}
		m[gram] = kept
	}
}

func addFile(m map[uint32][]uint32, gram, id uint32) {
	ids := m[gram]
	i := sort.Search(len(ids), func(n int) bool { return ids[n] >= id })
	if i < len(ids) && ids[i] == id {
		return
	}
	ids = append(ids, 0)
	copy(ids[i+1:], ids[i:])
	ids[i] = id
	m[gram] = ids
}

func postingList(m map[uint32][]uint32) []Posting {
	if len(m) == 0 {
		return nil
	}
	out := make([]Posting, 0, len(m))
	for gram, ids := range m {
		out = append(out, Posting{Trigram: gram, FileIDs: ids})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Trigram < out[j].Trigram })
	return out
}

func uniqueU32(grams []uint32) []uint32 {
	if len(grams) == 0 {
		return nil
	}
	cp := append([]uint32(nil), grams...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	out := cp[:1]
	for _, gram := range cp[1:] {
		if gram != out[len(out)-1] {
			out = append(out, gram)
		}
	}
	return out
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
