// Package daemon serves one worktree on a user-only Unix socket.
package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"

	"context-engine/internal/fuzzy"
	"context-engine/internal/index"
	"context-engine/internal/query"
	"context-engine/internal/search"
	"context-engine/internal/store"
)

const defaultWait = 30 * time.Second

// Daemon indexes one absolute root and answers find and status.
type Daemon struct {
	root  string
	store *store.Store
	wait  time.Duration

	mu        sync.Mutex
	listed    int
	indexed   int
	symbolled int
	toSymbol  int
	errors    int

	ready chan struct{}
	once  sync.Once
	bg    sync.WaitGroup

	snapDir  string
	saveMu   sync.Mutex
	dirty    bool
	lastSave time.Time
}

// New returns a daemon for root. Root must be a directory.
func New(root string) (*Daemon, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("root is not a directory")
	}
	return &Daemon{
		root:  abs,
		store: store.New(),
		wait:  defaultWait,
		ready: make(chan struct{}),
	}, nil
}

// Serve listens on <root>/.context-engine/daemon.sock and builds the file list.
// It returns after ctx is cancelled. The socket is removed on the way out.
func Serve(ctx context.Context, root string) error {
	d, err := New(root)
	if err != nil {
		return err
	}
	return d.Serve(ctx)
}

// Serve accepts one JSON frame per connection.
func (d *Daemon) Serve(ctx context.Context) error {
	dirFile, err := openStateDir(d.root)
	if err != nil {
		return err
	}
	defer dirFile.Close()
	dirfd := int(dirFile.Fd())
	if err := unix.Unlinkat(dirfd, "daemon.sock", 0); err != nil && err != unix.ENOENT {
		return err
	}
	dir := filepath.Join(d.root, ".context-engine")
	if err := stateDirMatches(dirFile, dir); err != nil {
		return err
	}
	sock := filepath.Join(dir, "daemon.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := chmodSocket(sock); err != nil {
		ln.Close()
		return err
	}
	if err := writePid(dirFile); err != nil {
		ln.Close()
		return err
	}
	d.bg.Add(1)
	go func() {
		defer d.bg.Done()
		d.Build(ctx)
	}()
	defer d.bg.Wait()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	defer unix.Unlinkat(dirfd, "daemon.sock", 0)
	defer unix.Unlinkat(dirfd, "daemon.pid", 0)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go d.handleConn(ctx, conn)
	}
}

func (d *Daemon) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	var req query.Request
	if err := query.ReadFrame(conn, &req); err != nil {
		return
	}
	resp := d.Handle(ctx, req)
	query.WriteFrame(conn, resp)
}

// Handle runs one operation.
func (d *Daemon) Handle(ctx context.Context, req query.Request) query.Response {
	if hasDotDot(req.Path) {
		return d.fail("invalid_query", "path leaves the root")
	}
	switch req.Op {
	case "status":
		return d.statusResponse(true)
	case "find":
		return d.find(ctx, req)
	case "search":
		return d.search(ctx, req)
	default:
		return d.fail("invalid_query", "unknown operation")
	}
}

// Build walks the worktree, publishes the file list, then the trigram postings.
// A version-1 snapshot keeps file ids and skips the read when the size matches
// and that file is already trigrammed. The snapshot is saved once trigrams are queryable.
func (d *Daemon) Build(ctx context.Context) error {
	dir, dirErr := ensureStateDir(d.root)
	if dirErr != nil {
		d.bumpError()
		d.once.Do(func() { close(d.ready) })
		return dirErr
	}
	d.snapDir = filepath.Join(dir, "snapshot")
	loaded := d.store.Load(d.snapDir)
	prev := map[string]store.FileRecord{}
	if loaded {
		for _, rec := range d.store.View().Files {
			prev[rec.Path] = rec
		}
	}
	// Size is compared first. A same-size edit made while this process is down
	// stays cached until the size changes or a watch event reads the file.
	files, dirs, walkErrors, err := index.ScanReusing(d.root, func(rel string, size int64) ([]byte, bool) {
		old, ok := prev[rel]
		if !ok || old.Size != size {
			return nil, false
		}
		return old.Hash, true
	})
	d.publishScan(files, loaded, prev)
	d.mu.Lock()
	d.errors += walkErrors
	d.mu.Unlock()
	d.refreshCounts()
	d.once.Do(func() { close(d.ready) })
	triErr := d.indexTrigrams(ctx)
	d.refreshCounts()
	d.noteDirty()
	d.flushSave(true)
	d.bg.Add(1)
	go func() {
		defer d.bg.Done()
		d.watch(ctx, dirs)
	}()
	if err != nil {
		return err
	}
	return triErr
}

func (d *Daemon) indexTrigrams(ctx context.Context) error {
	view := d.store.View()
	var grams []store.FileGrams
	for _, file := range view.Files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if file.Trigrammed {
			continue
		}
		var got []uint32
		if file.Hash != nil {
			body, err := index.Contents(d.root, file.Path)
			if err != nil {
				d.bumpError()
			} else {
				got = search.Trigrams(body)
			}
		}
		grams = append(grams, store.FileGrams{Path: file.Path, Grams: got})
	}
	phase := ""
	if view.Phase != "symbols" && view.Phase != "ready" {
		phase = "symbols"
	}
	if len(grams) > 0 || phase != "" {
		d.store.Swap(store.Update{Grams: grams, Phase: phase})
	}
	return nil
}

func (d *Daemon) publishScan(files []index.File, loaded bool, prev map[string]store.FileRecord) {
	if !loaded {
		inputs := make([]store.Input, len(files))
		for i, file := range files {
			inputs[i] = store.Input{Path: file.Path, Size: file.Size, Hash: file.Hash}
		}
		d.store.PublishFiles(inputs)
		return
	}
	seen := make(map[string]bool, len(files))
	var upserts []store.Input
	for _, file := range files {
		seen[file.Path] = true
		old, ok := prev[file.Path]
		if ok && old.Size == file.Size && bytes.Equal(old.Hash, file.Hash) {
			continue
		}
		upserts = append(upserts, store.Input{Path: file.Path, Size: file.Size, Hash: file.Hash})
	}
	var deleted []uint32
	for path, rec := range prev {
		if !seen[path] {
			deleted = append(deleted, rec.ID)
		}
	}
	if len(upserts) > 0 || len(deleted) > 0 {
		d.store.Swap(store.Update{Upserts: upserts, Deleted: deleted})
	}
}

func (d *Daemon) find(ctx context.Context, req query.Request) query.Response {
	if req.Limit < 1 {
		return d.fail("invalid_query", "limit must be at least 1")
	}
	scope := req.Scope
	if scope == "" {
		scope = "path"
	}
	if scope != "path" && scope != "symbol" && scope != "both" {
		return d.fail("invalid_query", "unknown scope")
	}
	if err := d.waitReady(ctx); err != nil {
		if errors.Is(err, errNotReady) {
			return d.fail("not_ready", "file list is not published")
		}
		return d.fail("cancelled", "request cancelled")
	}
	view := d.store.View()
	found := fuzzy.Find(view.Files, req.Query, scope, req.Limit)
	hits := make([]query.Hit, len(found))
	for i, hit := range found {
		hits[i] = query.Hit{Path: hit.Path, Kind: hit.Kind, Line: hit.Line, Score: hit.Score}
	}
	resp := d.statusResponse(false)
	resp.OK = true
	resp.Partial = false
	resp.Hits = hits
	resp.Truncated = len(hits) == req.Limit && len(view.Files) > req.Limit && req.Query == ""
	return resp
}

func (d *Daemon) search(ctx context.Context, req query.Request) query.Response {
	if req.Limit < 0 || req.PerFile < 0 {
		return d.fail("invalid_query", "limit must be at least 1")
	}
	if err := d.waitSearch(ctx, req.Partial); err != nil {
		if errors.Is(err, errNotReady) {
			return d.fail("not_ready", "text index is not ready")
		}
		return d.fail("cancelled", "request cancelled")
	}
	view := d.store.View()
	result, err := search.Search(ctx, d.root, view, search.Opts{
		Query:         req.Query,
		Regex:         req.Regex,
		CaseSensitive: req.Case,
		Word:          req.Word,
		Glob:          req.Glob,
		MaxFiles:      req.Limit,
		MaxPerFile:    req.PerFile,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return d.fail("cancelled", "request cancelled")
		}
		return d.fail("invalid_query", err.Error())
	}
	hits := make([]query.Hit, len(result.Hits))
	for i, hit := range result.Hits {
		hits[i] = query.Hit{
			Path: hit.Path, Line: hit.Line, Pre: hit.Pre, Mid: hit.Mid, Post: hit.Post,
			Def: hit.Def, Symbol: hit.SymbolID, Cut: hit.Cut, Runes: hit.Runes,
		}
	}
	resp := d.statusResponse(false)
	resp.OK = true
	resp.Partial = result.Partial
	resp.Scanned = result.Scanned
	resp.Truncated = result.Truncated
	resp.Hits = hits
	return resp
}

func (d *Daemon) waitSearch(ctx context.Context, partial bool) error {
	if err := d.waitReady(ctx); err != nil {
		return err
	}
	if partial {
		return nil
	}
	timer := time.NewTimer(d.wait)
	defer timer.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		phase := d.store.View().Phase
		if phase == "symbols" || phase == "ready" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errNotReady
		case <-tick.C:
		}
	}
}

func (d *Daemon) waitReady(ctx context.Context) error {
	timer := time.NewTimer(d.wait)
	defer timer.Stop()
	select {
	case <-d.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errNotReady
	}
}

func (d *Daemon) statusResponse(indexPartial bool) query.Response {
	view := d.store.View()
	d.mu.Lock()
	listed := d.listed
	indexed := d.indexed
	symbolled := d.symbolled
	toSymbol := d.toSymbol
	errs := d.errors
	d.mu.Unlock()
	if listed == 0 && view != nil {
		listed = len(view.Files)
	}
	phase := "walking"
	if view != nil && view.Phase != "" {
		phase = view.Phase
	}
	partial := phase != "ready"
	if !indexPartial {
		partial = false
	}
	return query.Response{
		OK:      true,
		Partial: partial,
		Status: query.Status{
			Phase:          phase,
			Message:        message(phase, indexed, listed, symbolled, toSymbol),
			FilesListed:    listed,
			FilesIndexed:   indexed,
			FilesSymbolled: symbolled,
			Partial:        phase != "ready",
			Errors:         errs,
		},
	}
}

func (d *Daemon) fail(code, msg string) query.Response {
	resp := d.statusResponse(true)
	resp.OK = false
	resp.Partial = false
	resp.Error = &query.Error{Code: code, Message: msg}
	return resp
}

func message(phase string, indexed, listed, symbolled, toSymbol int) string {
	switch phase {
	case "indexing":
		return fmt.Sprintf("Text index %d/%d. Search is partial.", indexed, listed)
	case "symbols":
		return fmt.Sprintf("Search ready. Symbols %d/%d.", symbolled, toSymbol)
	case "ready":
		return "Index ready."
	default:
		return "Indexing filenames."
	}
}

func (d *Daemon) watch(ctx context.Context, dirs []string) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		d.bumpError()
		return
	}
	defer watcher.Close()
	for _, dir := range dirs {
		if err := watcher.Add(dir); err != nil {
			d.bumpError()
		}
	}
	pending := map[string]time.Time{}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			d.flushPending(pending)
			d.flushSave(true)
			return
		case ev, ok := <-watcher.Events:
			if !ok {
				return
			}
			pending[ev.Name] = time.Now().Add(100 * time.Millisecond)
			if ev.Has(fsnotify.Create) {
				info, err := os.Lstat(ev.Name)
				if err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
					if err := watcher.Add(ev.Name); err != nil {
						d.bumpError()
					}
				}
			}
		case _, ok := <-watcher.Errors:
			if !ok {
				return
			}
			d.bumpError()
		case now := <-tick.C:
			for path, due := range pending {
				if !now.Before(due) {
					delete(pending, path)
					d.applyPath(path)
				}
			}
			d.flushSave(false)
		}
	}
}

func (d *Daemon) flushPending(pending map[string]time.Time) {
	for path := range pending {
		d.applyPath(path)
	}
}

func (d *Daemon) applyPath(full string) {
	rel, err := filepath.Rel(d.root, full)
	if err != nil {
		return
	}
	rel = filepath.ToSlash(rel)
	if rel == "." || hasDotDot(rel) {
		return
	}
	file, listed, err := index.Lookup(d.root, rel)
	if err != nil {
		d.bumpError()
	}
	id := d.fileID(rel)
	if !listed {
		if id != 0 {
			d.store.Swap(store.Update{Deleted: []uint32{id}, Phase: "symbols"})
			d.noteDirty()
		}
		d.refreshCounts()
		return
	}
	if old, ok := d.record(rel); ok && old.Trigrammed && old.Size == file.Size && bytes.Equal(old.Hash, file.Hash) {
		return
	}
	var grams []uint32
	if file.Hash != nil {
		body, readErr := index.Contents(d.root, rel)
		if readErr != nil {
			d.bumpError()
		} else {
			grams = search.Trigrams(body)
		}
	}
	d.store.Swap(store.Update{
		Upserts: []store.Input{{Path: file.Path, Size: file.Size, Hash: file.Hash}},
		Grams:   []store.FileGrams{{Path: file.Path, Grams: grams}},
		Phase:   "symbols",
	})
	d.noteDirty()
	d.refreshCounts()
}

func (d *Daemon) fileID(rel string) uint32 {
	view := d.store.View()
	for _, file := range view.Files {
		if file.Path == rel {
			return file.ID
		}
	}
	return 0
}

func (d *Daemon) record(rel string) (store.FileRecord, bool) {
	for _, file := range d.store.View().Files {
		if file.Path == rel {
			return file, true
		}
	}
	return store.FileRecord{}, false
}

func (d *Daemon) refreshCounts() {
	view := d.store.View()
	listed := len(view.Files)
	indexed := 0
	toSymbol := 0
	symbolled := 0
	for _, file := range view.Files {
		if file.Trigrammed {
			indexed++
		}
		if file.Hash != nil {
			toSymbol++
			if file.Symbolled {
				symbolled++
			}
		}
	}
	d.mu.Lock()
	d.listed = listed
	d.indexed = indexed
	d.toSymbol = toSymbol
	d.symbolled = symbolled
	d.mu.Unlock()
}

func (d *Daemon) noteDirty() {
	d.saveMu.Lock()
	d.dirty = true
	d.saveMu.Unlock()
}

func (d *Daemon) flushSave(force bool) {
	d.saveMu.Lock()
	defer d.saveMu.Unlock()
	if d.snapDir == "" || !d.dirty {
		return
	}
	if !force && time.Since(d.lastSave) < 2*time.Second {
		return
	}
	if err := d.store.Save(d.snapDir); err != nil {
		d.bumpError()
		return
	}
	d.dirty = false
	d.lastSave = time.Now()
}

func (d *Daemon) bumpError() {
	d.mu.Lock()
	d.errors++
	d.mu.Unlock()
}

// apply is used by the race test to swap while finds are in flight.
func (d *Daemon) apply(update store.Update) {
	d.store.Swap(update)
}

func hasDotDot(rel string) bool {
	if rel == "" {
		return false
	}
	for _, part := range split(rel) {
		if part == ".." {
			return true
		}
	}
	return false
}

func split(rel string) []string {
	out := []string{}
	start := 0
	for i := 0; i <= len(rel); i++ {
		if i == len(rel) || rel[i] == '/' || rel[i] == '\\' {
			out = append(out, rel[start:i])
			start = i + 1
		}
	}
	return out
}

func ensureStateDir(root string) (string, error) {
	dir := filepath.Join(root, ".context-engine")
	info, err := os.Lstat(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", err
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return "", err
		}
		return dir, nil
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf(".context-engine is a symlink")
	}
	return dir, nil
}

func openStateDir(root string) (*os.File, error) {
	dir, err := ensureStateDir(root)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), dir)
	if err := f.Chmod(0o700); err != nil {
		f.Close()
		return nil, err
	}
	if err := stateDirMatches(f, dir); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func stateDirMatches(f *os.File, dir string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	lst, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if lst.Mode()&os.ModeSymlink != 0 || !os.SameFile(st, lst) {
		return fmt.Errorf(".context-engine is a symlink")
	}
	return nil
}

func chmodSocket(path string) error {
	// fchmod on a unix socket fd returns EINVAL on macOS. Lstat rejects a
	// symlink so chmod cannot follow one out of the state directory.
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("daemon socket is a symlink")
	}
	return os.Chmod(path, 0o600)
}

func writePid(dir *os.File) error {
	dirfd := int(dir.Fd())
	var st unix.Stat_t
	err := unix.Fstatat(dirfd, "daemon.pid", &st, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
		if err := unix.Unlinkat(dirfd, "daemon.pid", 0); err != nil {
			return err
		}
	} else if err != nil && err != unix.ENOENT {
		return err
	}
	fd, err := unix.Openat(dirfd, "daemon.pid", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err == unix.EEXIST {
		fd, err = unix.Openat(dirfd, "daemon.pid", unix.O_WRONLY|unix.O_TRUNC|unix.O_NOFOLLOW, 0o600)
	}
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), "daemon.pid")
	defer f.Close()
	_, err = fmt.Fprintf(f, "%d\n", os.Getpid())
	return err
}

var errNotReady = errors.New("not ready")
