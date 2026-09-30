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

// Snapshot is an immutable file list. Readers keep the pointer they received.
type Snapshot struct {
	Phase string
	Files []FileRecord
}

// Input is a file the indexer wants stored.
type Input struct {
	Path string
	Size int64
	Hash []byte
}

// Update is an incremental change. Deleted entries are file ids.
type Update struct {
	Upserts []Input
	Deleted []uint32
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
	deleted := map[uint32]bool{}
	for _, id := range update.Deleted {
		deleted[id] = true
	}
	byPath := make(map[string]FileRecord, len(prev.Files))
	for _, rec := range prev.Files {
		if deleted[rec.ID] {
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
	recs := make([]FileRecord, 0, len(byPath))
	for _, rec := range byPath {
		recs = append(recs, rec)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Path < recs[j].Path })
	s.snap = &Snapshot{Phase: prev.Phase, Files: recs}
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
	payload := diskPayload{Files: make([]diskFile, len(view.Files))}
	for i, rec := range view.Files {
		payload.Files[i] = diskFile{
			ID: rec.ID, Path: rec.Path, Size: rec.Size, Hash: cloneBytes(rec.Hash),
			Trigrammed: rec.Trigrammed, Symbolled: rec.Symbolled,
			Lower: rec.Lower, NameStart: rec.NameStart,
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
	return &Snapshot{Phase: phase, Files: files}, maxID + 1, true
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
