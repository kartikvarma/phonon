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
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"

	"phonon/internal/embed"
	"phonon/internal/fuzzy"
	"phonon/internal/grammar"
	"phonon/internal/index"
	"phonon/internal/query"
	"phonon/internal/search"
	"phonon/internal/store"
	"phonon/internal/symbols"
	"phonon/internal/tokens"
	"phonon/internal/vectors"
)

const defaultWait = 30 * time.Second

// Daemon indexes one absolute root and answers find and status.
type Daemon struct {
	root  string
	store *store.Store
	wait  time.Duration

	mu          sync.Mutex
	listed      int
	indexed     int
	symbolled   int
	toSymbol    int
	errors      int
	unavailable []string
	cache       grammar.Cache

	ready chan struct{}
	once  sync.Once
	bg    sync.WaitGroup

	snapDir  string
	saveMu   sync.Mutex
	dirty    bool
	lastSave time.Time

	loadMs     int64
	walkMs     int64
	trigramMs  int64
	symbolMs   int64
	saveMs     int64
	indexBytes int64
	logMu      sync.Mutex
	logPath    string

	embedMu    sync.Mutex
	embedPath  string
	embedMod   time.Time
	embedSize  int64
	embedEnv   string
	embedCfg   embed.Config
	embedCfgOK bool

	// Embedding pass state. embedRun serializes passes; the rest is under mu.
	openBackend      func(embed.ModelSpec) (embed.Backend, error)
	backendMu        sync.Mutex
	backend          embed.Backend
	backendModel     string
	backendDims      int
	embedQuiet       time.Duration
	embedKick        chan struct{}
	embedRun         sync.Mutex
	embedFull        bool
	embedDirty       map[uint32]bool
	embedding        bool
	embedUnavailable bool
	chunksDone       int
	chunksTotal      int
	filesEmbedded    int
	chunksEmbedded   int
	embedMs          int64
	vecs              *vectors.Set
	vecModel          string
	vecDims           int
	vecInlineMax      int
	vecTmpTTL         time.Duration
	rootMu            sync.RWMutex
	rootFile          *os.File
	afterStateDirOpen func()
	beforeTmpRename   func()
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
	d := &Daemon{
		root:       abs,
		store:      store.New(),
		wait:       defaultWait,
		ready:      make(chan struct{}),
		cache:      grammar.Default(),
		embedQuiet: 750 * time.Millisecond,
		embedKick:  make(chan struct{}, 1),
		embedDirty: map[uint32]bool{},
		vecTmpTTL:  defaultVecTmpTTL,
	}
	d.openBackend = func(spec embed.ModelSpec) (embed.Backend, error) {
		dir, err := embed.CacheDir()
		if err != nil {
			return nil, err
		}
		return embed.OpenBackend(spec, dir, func(line string) { d.logf("WARN stage=embed %s", line) })
	}
	return d, nil
}

// Serve listens on <root>/.phonon/daemon.sock and builds the file list.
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
	defer d.closeBackend()
	rfd, err := unix.Open(d.root, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	rootFile := os.NewFile(uintptr(rfd), d.root)
	d.rootMu.Lock()
	d.rootFile = rootFile
	d.rootMu.Unlock()
	defer func() {
		d.rootMu.Lock()
		rf := d.rootFile
		d.rootFile = nil
		d.rootMu.Unlock()
		if rf != nil {
			_ = rf.Close()
		}
	}()
	dirFile, err := openStateDir(d.root)
	if err != nil {
		return err
	}
	defer dirFile.Close()
	dirfd := int(dirFile.Fd())
	if err := unix.Unlinkat(dirfd, "daemon.sock", 0); err != nil && err != unix.ENOENT {
		return err
	}
	dir := filepath.Join(d.root, ".phonon")
	if err := stateDirMatches(dirFile, dir); err != nil {
		return err
	}
	d.cleanupTmp(true)
	d.setLogDir(dir)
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
	defer d.cleanupTmp(true)
	d.bg.Add(2)
	go func() {
		defer d.bg.Done()
		d.Build(ctx)
	}()
	go func() {
		defer d.bg.Done()
		d.tmpLoop(ctx)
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
		d.bg.Add(1)
		go func(c net.Conn) {
			defer d.bg.Done()
			d.handleConn(ctx, c)
		}(conn)
	}
}

func (d *Daemon) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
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
	case "define":
		return d.define(ctx, req)
	case "callers":
		return d.callers(ctx, req)
	case "map":
		return d.symbolMap(ctx, req)
	case "pack":
		return d.pack(ctx, req)
	case "tokens":
		return d.exportTokens(ctx, req)
	default:
		return d.fail("invalid_query", "unknown operation")
	}
}

// Build walks the worktree, publishes the file list, then the trigram postings.
// A snapshot keeps file ids and skips reads when size and mtime match
// and that file is already trigrammed. The snapshot is saved once trigrams are queryable.
func (d *Daemon) Build(ctx context.Context) error {
	dir, dirErr := ensureStateDir(d.root)
	if dirErr != nil {
		d.bumpError()
		d.once.Do(func() { close(d.ready) })
		return dirErr
	}
	d.setLogDir(dir)
	d.snapDir = filepath.Join(dir, "snapshot")
	if snapErr := ensureDir(d.snapDir); snapErr != nil {
		d.bumpError()
		d.once.Do(func() { close(d.ready) })
		return snapErr
	}
	tLoad := time.Now()
	loaded := d.store.Load(d.snapDir)
	loadMs := time.Since(tLoad).Milliseconds()
	prev := map[string]store.FileRecord{}
	if loaded {
		for _, rec := range d.store.View().Files {
			prev[rec.Path] = rec
		}
		indexBytes := snapshotPayloadBytes(d.snapDir)
		d.mu.Lock()
		d.loadMs = loadMs
		if indexBytes > 0 {
			d.indexBytes = indexBytes
		}
		d.mu.Unlock()
		d.logf("INFO phase=load duration_ms=%d bytes=%d files=%d", loadMs, indexBytes, len(prev))
	} else if _, statErr := os.Lstat(filepath.Join(d.snapDir, "manifest.gob")); statErr == nil {
		d.logf("WARN stage=load path=%q err=invalid_or_corrupt_snapshot", d.snapDir)
	}
	tWalk := time.Now()
	files, dirs, walkErrors, err := index.ScanMeta(d.root)
	walkMs := time.Since(tWalk).Milliseconds()
	if err != nil {
		d.logError("walk", d.root, err)
	}
	d.publishScan(files, loaded, prev)
	d.mu.Lock()
	d.walkMs = walkMs
	d.errors += walkErrors
	d.mu.Unlock()
	if walkErrors > 0 {
		d.logf("WARN phase=walk path=%q unreadable_entries=%d", d.root, walkErrors)
	}
	d.logf("INFO phase=walk duration_ms=%d files_listed=%d dirs=%d errors=%d", walkMs, len(files), len(dirs), walkErrors)
	d.refreshCounts()
	d.once.Do(func() { close(d.ready) })
	if d.cache == nil {
		d.cache = grammar.Outline{}
	}
	d.cache.Start(extensions(files))
	tTri := time.Now()
	triErr := d.indexTrigrams(ctx)
	trigramMs := time.Since(tTri).Milliseconds()
	d.refreshCounts()
	d.mu.Lock()
	d.trigramMs = trigramMs
	indexed := d.indexed
	d.mu.Unlock()
	d.logf("INFO phase=trigrams duration_ms=%d files_indexed=%d", trigramMs, indexed)
	d.noteDirty()
	d.flushSave(true)
	tSym := time.Now()
	d.symbolPass(ctx)
	symbolMs := time.Since(tSym).Milliseconds()
	d.refreshCounts()
	d.mu.Lock()
	d.symbolMs = symbolMs
	symbolled := d.symbolled
	d.mu.Unlock()
	d.logf("INFO phase=symbols duration_ms=%d files_symbolled=%d", symbolMs, symbolled)
	d.noteDirty()
	d.flushSave(true)
	d.mu.Lock()
	indexBytes := d.indexBytes
	errs := d.errors
	d.mu.Unlock()
	d.logf("INFO phase=ready total_ms=%d load_ms=%d walk_ms=%d trigram_ms=%d symbol_ms=%d index_bytes=%d errors=%d",
		loadMs+walkMs+trigramMs+symbolMs, loadMs, walkMs, trigramMs, symbolMs, indexBytes, errs)
	d.bg.Add(2)
	go func() {
		defer d.bg.Done()
		d.watch(ctx, dirs)
	}()
	go func() {
		defer d.bg.Done()
		d.embedLoop(ctx)
	}()
	d.embedPass(ctx, nil)
	if err != nil {
		return err
	}
	return triErr
}

func (d *Daemon) indexTrigrams(ctx context.Context) error {
	view := d.store.View()
	var todo []store.FileRecord
	for _, file := range view.Files {
		if !file.Trigrammed {
			todo = append(todo, file)
		}
	}
	var upserts []store.Input
	var grams []store.FileGrams
	if len(todo) > 0 {
		type result struct {
			upsert store.Input
			grams  store.FileGrams
		}
		workers := runtime.GOMAXPROCS(0)
		if workers < 1 {
			workers = 1
		}
		if workers > len(todo) {
			workers = len(todo)
		}
		jobs := make(chan store.FileRecord)
		results := make(chan result, workers*2)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for file := range jobs {
					if ctx.Err() != nil {
						continue
					}
					body, size, mtime, hash, readErr := index.ReadAndHash(d.root, file.Path)
					var got []uint32
					if readErr != nil {
						d.logError("trigram_read", file.Path, readErr)
						size = file.Size
						mtime = file.Mtime
					} else if hash != nil {
						got = search.Trigrams(body)
					}
					d.mu.Lock()
					d.indexed++
					d.mu.Unlock()
					results <- result{
						upsert: store.Input{Path: file.Path, Size: size, Mtime: mtime, Hash: hash},
						grams:  store.FileGrams{Path: file.Path, Grams: got},
					}
				}
			}()
		}
		go func() {
			defer close(jobs)
			for _, file := range todo {
				select {
				case jobs <- file:
				case <-ctx.Done():
					return
				}
			}
		}()
		go func() {
			wg.Wait()
			close(results)
		}()
		upserts = make([]store.Input, 0, len(todo))
		grams = make([]store.FileGrams, 0, len(todo))
		for res := range results {
			upserts = append(upserts, res.upsert)
			grams = append(grams, res.grams)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	phase := ""
	if view.Phase != "symbols" && view.Phase != "ready" {
		phase = "symbols"
	}
	if len(upserts) > 0 || len(grams) > 0 || phase != "" {
		d.store.Swap(store.Update{Upserts: upserts, Grams: grams, Phase: phase})
	}
	return nil
}

func (d *Daemon) publishScan(files []index.File, loaded bool, prev map[string]store.FileRecord) {
	if !loaded {
		inputs := make([]store.Input, len(files))
		for i, file := range files {
			inputs[i] = store.Input{Path: file.Path, Size: file.Size, Mtime: file.Mtime, Hash: file.Hash}
		}
		d.store.PublishFiles(inputs)
		return
	}
	seen := make(map[string]bool, len(files))
	var upserts []store.Input
	for _, file := range files {
		seen[file.Path] = true
		old, ok := prev[file.Path]
		if ok && old.Size == file.Size && (old.Mtime == 0 || old.Mtime == file.Mtime) {
			continue
		}
		upserts = append(upserts, store.Input{Path: file.Path, Size: file.Size, Mtime: file.Mtime, Hash: file.Hash})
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
	found := d.rankFind(view, req.Query, scope, req.Limit)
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
	if req.Semantic {
		return d.semanticSearch(ctx, req)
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
		Symbols:       view.Symbols,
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

func (d *Daemon) semanticSearch(ctx context.Context, req query.Request) query.Response {
	view := d.store.View()
	limit := req.Limit
	if limit <= 0 {
		limit = 200
	}
	lex, err := tokens.LexicalHits(ctx, d.root, view, req.Query, tokens.LexOpts{
		Regex:         req.Regex,
		CaseSensitive: req.Case,
		Word:          req.Word,
		Glob:          req.Glob,
		MaxFiles:      limit,
		MaxPerFile:    req.PerFile,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return d.fail("cancelled", "request cancelled")
		}
		return d.fail("invalid_query", err.Error())
	}
	glob, err := search.CompileGlob(req.Glob)
	if err != nil {
		return d.fail("invalid_query", err.Error())
	}
	pathOf := make(map[uint32]string, len(view.Files))
	for _, file := range view.Files {
		pathOf[file.ID] = file.Path
	}
	vecHits, vecPartial := d.vectorHits(ctx, req.Query)
	vec := make([]tokens.RankInput, 0, len(vecHits))
	for _, hit := range vecHits {
		if glob != nil && !glob.MatchString(pathOf[hit.FileID]) {
			continue
		}
		vec = append(vec, tokens.RankInput{SymbolID: hit.SymbolID, FileID: hit.FileID})
	}
	ranked := tokens.Rank(view, vec, lex.Hits, req.Query)
	if glob != nil {
		filtered := ranked[:0]
		for _, row := range ranked {
			if glob.MatchString(pathOf[row.FileID]) {
				filtered = append(filtered, row)
			}
		}
		ranked = filtered
	}
	truncated := lex.Truncated || len(ranked) > limit
	if limit > len(ranked) {
		limit = len(ranked)
	}
	byID := make(map[uint64]store.Symbol, len(view.Symbols))
	for _, sym := range view.Symbols {
		byID[sym.ID] = sym
	}
	hits := make([]query.Hit, 0, limit)
	for _, row := range ranked[:limit] {
		sym, ok := byID[row.SymbolID]
		if !ok {
			continue
		}
		hits = append(hits, query.Hit{
			Path: pathOf[sym.FileID], Line: sym.StartLine, Kind: sym.Kind, Name: sym.Name, Symbol: sym.ID,
		})
	}
	resp := d.statusResponse(false)
	resp.OK = true
	resp.Partial = lex.Partial || vecPartial
	resp.Scanned = lex.Scanned
	resp.Truncated = truncated
	resp.Semantic = true
	resp.Hits = hits
	return resp
}

// vectorHits embeds text and searches the resident set.
// The bool is true when the vector list is incomplete.
func (d *Daemon) vectorHits(ctx context.Context, text string) ([]tokens.VectorHit, bool) {
	if !embed.EmbeddingsEnabled() || strings.TrimSpace(text) == "" {
		return nil, true
	}
	cfg, ok := d.cachedEmbedConfig()
	if !ok {
		d.closeBackend()
		return nil, true
	}
	spec, err := embed.Lookup(cfg.Model)
	if err != nil || spec.ID == "none" || spec.Pooling == "" {
		d.closeBackend()
		return nil, true
	}
	dims := spec.DefaultDims
	if cfg.Dims > 0 && cfg.Dims <= spec.NativeDims && cfg.Dims%8 == 0 {
		dims = cfg.Dims
		spec.DefaultDims = dims
	}
	d.mu.Lock()
	set := d.vecs
	embedding := d.embedding
	unavailable := d.embedUnavailable
	model, width := d.vecModel, d.vecDims
	d.mu.Unlock()
	if unavailable || set == nil || set.Len() == 0 || model != spec.ID || width != dims {
		return nil, true
	}
	backend, err := d.session(spec)
	if err != nil {
		return nil, true
	}
	vecs, err := backend.Embed(ctx, []string{spec.FormatQuery(text)})
	if err != nil || len(vecs) != 1 {
		return nil, true
	}
	found, err := set.Search(vecs[0], 128)
	if err != nil {
		return nil, true
	}
	hits := make([]tokens.VectorHit, len(found))
	for i, hit := range found {
		hits[i] = tokens.VectorHit{SymbolID: hit.SymbolID, FileID: hit.FileID, Score: float64(hit.Score)}
	}
	return hits, embedding
}

// session returns the resident backend for spec, opening it once per model and width.
func (d *Daemon) session(spec embed.ModelSpec) (embed.Backend, error) {
	d.backendMu.Lock()
	defer d.backendMu.Unlock()
	if d.backend != nil && d.backendModel == spec.ID && d.backendDims == spec.DefaultDims {
		return d.backend, nil
	}
	if d.backend != nil {
		_ = d.backend.Close()
		d.backend = nil
	}
	backend, err := d.openBackend(spec)
	if err != nil {
		return nil, err
	}
	d.backend = backend
	d.backendModel = spec.ID
	d.backendDims = spec.DefaultDims
	return backend, nil
}

func (d *Daemon) closeBackend() {
	d.backendMu.Lock()
	defer d.backendMu.Unlock()
	if d.backend != nil {
		_ = d.backend.Close()
		d.backend = nil
	}
}

func (d *Daemon) selectedProvider() string {
	d.backendMu.Lock()
	b := d.backend
	d.backendMu.Unlock()
	if b == nil {
		return ""
	}
	return b.Info().Provider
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

func (d *Daemon) embeddingStatus() (model, accel, suffix string) {
	if !embed.EmbeddingsEnabled() {
		return "", "", ""
	}
	cfg, ok := d.cachedEmbedConfig()
	if !ok {
		return "", "", ""
	}
	spec, err := embed.Lookup(cfg.Model)
	if err != nil || spec.ID == "none" || spec.Pooling == "" {
		return "", "", ""
	}
	dir, err := embed.CacheDir()
	if err != nil {
		return spec.ID, cfg.Accelerator, ""
	}
	lock := filepath.Join(dir, "models", spec.ID+".lock")
	if _, err := os.Stat(lock); err != nil {
		return spec.ID, cfg.Accelerator, ""
	}
	if active, pct := embed.DownloadStatus(dir, spec.ID); active {
		suffix = fmt.Sprintf(" Downloading %s (%d%%).", spec.ID, pct)
	}
	return spec.ID, cfg.Accelerator, suffix
}

func (d *Daemon) cachedEmbedConfig() (embed.Config, bool) {
	path, err := embed.ConfigPath()
	if err != nil {
		return embed.Config{}, false
	}
	envModel := os.Getenv("PHONON_MODEL")
	st, statErr := os.Stat(path)
	if statErr != nil {
		d.embedMu.Lock()
		d.embedCfgOK = false
		d.embedMu.Unlock()
		cfg, loadErr := embed.LoadConfig()
		if loadErr != nil {
			return embed.Config{}, false
		}
		return cfg, true
	}
	d.embedMu.Lock()
	if d.embedCfgOK && d.embedPath == path && d.embedMod.Equal(st.ModTime()) && d.embedSize == st.Size() && d.embedEnv == envModel {
		cfg := d.embedCfg
		d.embedMu.Unlock()
		return cfg, true
	}
	d.embedMu.Unlock()
	cfg, loadErr := embed.LoadConfig()
	d.embedMu.Lock()
	defer d.embedMu.Unlock()
	if loadErr != nil {
		d.embedCfgOK = false
		return embed.Config{}, false
	}
	d.embedPath = path
	d.embedMod = st.ModTime()
	d.embedSize = st.Size()
	d.embedEnv = envModel
	d.embedCfg = cfg
	d.embedCfgOK = true
	return cfg, true
}

func (d *Daemon) statusResponse(indexPartial bool) query.Response {
	view := d.store.View()
	d.mu.Lock()
	listed := d.listed
	indexed := d.indexed
	symbolled := d.symbolled
	toSymbol := d.toSymbol
	errs := d.errors
	unavailable := append([]string(nil), d.unavailable...)
	loadMs := d.loadMs
	walkMs := d.walkMs
	trigramMs := d.trigramMs
	symbolMs := d.symbolMs
	saveMs := d.saveMs
	indexBytes := d.indexBytes
	d.mu.Unlock()
	downloading := ""
	if d.cache != nil {
		downloading = d.cache.Downloading()
	}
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
	msg := message(phase, indexed, listed, symbolled, toSymbol, downloading, unavailable)
	model, accel, suffix := d.embeddingStatus()
	d.mu.Lock()
	embedding, embedUnavailable := d.embedding, d.embedUnavailable
	chunksDone, chunksTotal := d.chunksDone, d.chunksTotal
	filesEmbedded, chunksEmbedded, embedMs := d.filesEmbedded, d.chunksEmbedded, d.embedMs
	d.mu.Unlock()
	if model == "" {
		filesEmbedded, chunksEmbedded, embedMs = 0, 0, 0
	}
	statusPhase := phase
	if phase == "ready" && embedding {
		statusPhase = "embedding"
		msg = fmt.Sprintf("Symbols ready. Embeddings %d/%d.", chunksDone, chunksTotal)
	}
	if suffix == "" && model != "" && embedUnavailable {
		suffix = " Embeddings unavailable; using lexical and symbol index."
	}
	msg += suffix
	return query.Response{
		OK:      true,
		Partial: partial,
		Status: query.Status{
			Phase:          statusPhase,
			Message:        msg,
			FilesListed:    listed,
			FilesIndexed:   indexed,
			FilesSymbolled: symbolled,
			Grammar:        downloading,
			Partial:        phase != "ready",
			Errors:         errs,
			LoadMs:         loadMs,
			WalkMs:         walkMs,
			TrigramMs:      trigramMs,
			SymbolMs:       symbolMs,
			SaveMs:         saveMs,
			IndexBytes:     indexBytes,
			FilesEmbedded:  filesEmbedded,
			ChunksEmbedded: chunksEmbedded,
			EmbedMs:        embedMs,
			Accelerator:    accel,
			Provider:       d.selectedProvider(),
			Model:          model,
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

func message(phase string, indexed, listed, symbolled, toSymbol int, downloading string, unavailable []string) string {
	var msg string
	switch phase {
	case "indexing":
		msg = fmt.Sprintf("Text index %d/%d. Search is partial.", indexed, listed)
	case "symbols":
		msg = fmt.Sprintf("Search ready. Symbols %d/%d.", symbolled, toSymbol)
		if downloading != "" {
			msg += " Downloading " + downloading + " grammar."
		}
	case "ready":
		msg = "Index ready."
	default:
		msg = "Indexing filenames."
	}
	for _, lang := range unavailable {
		msg += " " + lang + " grammar unavailable; names in that language use the line outline."
	}
	return msg
}

func (d *Daemon) watch(ctx context.Context, dirs []string) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		d.logError("watch_init", d.root, err)
		return
	}
	defer watcher.Close()
	for _, dir := range dirs {
		if err := watcher.Add(dir); err != nil {
			d.logError("watch_add", dir, err)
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
						d.logError("watch_add", ev.Name, err)
					}
				}
			}
		case watchErr, ok := <-watcher.Errors:
			if !ok {
				return
			}
			d.logError("watch", d.root, watchErr)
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
		d.logError("watch_lookup", rel, err)
	}
	id := d.fileID(rel)
	if !listed {
		if id != 0 {
			d.store.Swap(store.Update{Deleted: []uint32{id}, Phase: "symbols"})
			d.finishPhase()
			d.noteDirty()
			d.markEmbed(id)
			d.logf("INFO phase=watch path=%q action=delete", rel)
		}
		d.refreshCounts()
		return
	}
	if old, ok := d.record(rel); ok && old.Trigrammed && old.Size == file.Size && bytes.Equal(old.Hash, file.Hash) {
		if !old.Symbolled && old.Hash != nil {
			d.symbolOne(old)
			d.markEmbed(old.ID)
		}
		return
	}
	var grams []uint32
	if file.Hash != nil {
		body, readErr := index.Contents(d.root, rel)
		if readErr != nil {
			d.logError("watch_read", rel, readErr)
		} else {
			grams = search.Trigrams(body)
		}
	}
	d.store.Swap(store.Update{
		Upserts: []store.Input{{Path: file.Path, Size: file.Size, Mtime: file.Mtime, Hash: file.Hash}},
		Grams:   []store.FileGrams{{Path: file.Path, Grams: grams}},
		Phase:   "symbols",
	})
	d.logf("INFO phase=watch path=%q action=update size=%d", rel, file.Size)
	if rec, ok := d.record(rel); ok && rec.Hash != nil {
		d.symbolOne(rec)
		d.markEmbed(rec.ID)
	} else {
		d.finishPhase()
		if ok {
			d.markEmbed(rec.ID)
		}
	}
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
	tSave := time.Now()
	if err := d.store.Save(d.snapDir); err != nil {
		d.logError("save", d.snapDir, err)
		return
	}
	saveMs := time.Since(tSave).Milliseconds()
	indexBytes := snapshotPayloadBytes(d.snapDir)
	d.mu.Lock()
	d.saveMs = saveMs
	if indexBytes > 0 {
		d.indexBytes = indexBytes
	}
	d.mu.Unlock()
	view := d.store.View()
	d.logf("INFO phase=save duration_ms=%d bytes=%d files=%d trigrams=%d symbols=%d edges=%d",
		saveMs, indexBytes, len(view.Files), view.TrigramCount(), len(view.Symbols), len(view.Edges))
	d.dirty = false
	d.lastSave = time.Now()
}

func (d *Daemon) bumpError() {
	d.mu.Lock()
	d.errors++
	d.mu.Unlock()
}

func (d *Daemon) setLogDir(dir string) {
	d.logMu.Lock()
	d.logPath = filepath.Join(dir, "daemon.log")
	d.logMu.Unlock()
}

func (d *Daemon) logf(format string, args ...any) {
	d.logMu.Lock()
	defer d.logMu.Unlock()
	if d.logPath == "" {
		return
	}
	fd, err := unix.Open(d.logPath, unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	f := os.NewFile(uintptr(fd), d.logPath)
	defer f.Close()
	line := fmt.Sprintf(format, args...)
	fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), line)
}

func (d *Daemon) logError(stage, path string, err error) {
	d.bumpError()
	d.logf("ERROR stage=%s path=%q err=%v", stage, path, err)
}

func snapshotPayloadBytes(snapDir string) int64 {
	info, err := os.Lstat(filepath.Join(snapDir, "files.gob"))
	if err != nil {
		return 0
	}
	return info.Size()
}

// apply is used by the race test to swap while finds are in flight.
func (d *Daemon) apply(update store.Update) {
	d.store.Swap(update)
}

func (d *Daemon) symbolPass(ctx context.Context) {
	if d.cache == nil {
		d.cache = grammar.Outline{}
	}
	view := d.store.View()
	var todo []store.FileRecord
	for _, file := range view.Files {
		if file.Symbolled || file.Hash == nil {
			continue
		}
		todo = append(todo, file)
	}
	if len(todo) > 0 {
		workers := runtime.GOMAXPROCS(0)
		if workers < 1 {
			workers = 1
		}
		if workers > len(todo) {
			workers = len(todo)
		}
		jobs := make(chan store.FileRecord)
		results := make(chan store.FileSymbols, workers*2)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for file := range jobs {
					if ctx.Err() != nil {
						continue
					}
					batch, ok := d.extractPath(file)
					if ok {
						results <- batch
					}
				}
			}()
		}
		go func() {
			defer close(jobs)
			for _, file := range todo {
				select {
				case jobs <- file:
				case <-ctx.Done():
					return
				}
			}
		}()
		go func() {
			wg.Wait()
			close(results)
		}()
		const batchSize = 256
		chunk := make([]store.FileSymbols, 0, batchSize)
		for batch := range results {
			chunk = append(chunk, batch)
			if len(chunk) >= batchSize {
				d.store.Swap(store.Update{Symbols: chunk})
				d.refreshCounts()
				chunk = chunk[:0]
			}
		}
		if len(chunk) > 0 {
			d.store.Swap(store.Update{Symbols: chunk})
		}
	}
	// Finish after extraction so a cached language is not held for one still downloading.
	unavailable := d.cache.Finish(ctx)
	d.mu.Lock()
	d.unavailable = unavailable
	d.mu.Unlock()
	d.resolveAndPhase()
}

func (d *Daemon) symbolOne(file store.FileRecord) {
	batch, ok := d.extractPath(file)
	if !ok {
		return
	}
	d.store.Swap(store.Update{Symbols: []store.FileSymbols{batch}})
	d.resolveAndPhase()
	d.noteDirty()
	d.refreshCounts()
}

func (d *Daemon) resolveAndPhase() {
	view := d.store.View()
	edges := symbols.Resolve(view.Files, view.Symbols, view.Edges)
	phase := "symbols"
	if allSymbolled(view) {
		phase = "ready"
	}
	d.store.Swap(store.Update{ReplaceEdges: true, Edges: edges, Phase: phase})
}

func (d *Daemon) finishPhase() {
	view := d.store.View()
	phase := "symbols"
	if allSymbolled(view) {
		phase = "ready"
	}
	if view.Phase != phase {
		d.store.Swap(store.Update{Phase: phase})
	}
}

func allSymbolled(view *store.Snapshot) bool {
	for _, file := range view.Files {
		if file.Hash != nil && !file.Symbolled {
			return false
		}
	}
	return true
}

func (d *Daemon) extractPath(file store.FileRecord) (store.FileSymbols, bool) {
	body, err := index.Contents(d.root, file.Path)
	if err != nil {
		d.logError("symbols_read", file.Path, err)
		syms, _, _ := symbols.FromTags(file.ID, file.Path, nil, nil, false, false)
		return store.FileSymbols{Path: file.Path, Symbols: syms}, true
	}
	syms, edges := d.extractBytes(file.ID, file.Path, body)
	return store.FileSymbols{Path: file.Path, Symbols: syms, Edges: edges}, true
}

func (d *Daemon) extractBytes(fileID uint32, filePath string, body []byte) (syms []store.Symbol, edges []store.Edge) {
	defer func() {
		if r := recover(); r != nil {
			d.logError("symbols_panic", filePath, fmt.Errorf("%v", r))
			syms, _, _ = symbols.FromTags(fileID, filePath, body, nil, false, false)
			edges = nil
		}
	}()
	if d.cache == nil {
		return symbols.Outline(fileID, filePath, body)
	}
	kind, caps, err := d.cache.Extract(filePath, body)
	if err != nil || kind == "failed" {
		extractErr := err
		if extractErr == nil {
			extractErr = fmt.Errorf("grammar extract failed")
		}
		d.logError("symbols_extract", filePath, extractErr)
		syms, _, _ = symbols.FromTags(fileID, filePath, body, nil, false, false)
		return syms, nil
	}
	switch kind {
	case "tags":
		syms, edges, failed := symbols.FromTags(fileID, filePath, body, caps, true, true)
		if failed {
			d.logError("symbols_tags", filePath, fmt.Errorf("tag query failed"))
		}
		return syms, edges
	case "notags":
		syms, edges, _ = symbols.FromTags(fileID, filePath, body, nil, false, true)
		return syms, edges
	default:
		return symbols.Outline(fileID, filePath, body)
	}
}

func (d *Daemon) rankFind(view *store.Snapshot, raw, scope string, limit int) []fuzzy.Hit {
	queryText := strings.TrimSpace(raw)
	var found []fuzzy.Hit
	if scope != "symbol" || queryText == "" {
		found = fuzzy.Find(view.Files, raw, "path", limit)
	}
	if scope != "path" && queryText != "" {
		found = append(found, symbols.FindSymbols(view, raw, limit)...)
	}
	if scope == "both" && queryText != "" {
		sort.SliceStable(found, func(i, j int) bool {
			if found[i].Score != found[j].Score {
				return found[i].Score > found[j].Score
			}
			if found[i].Path != found[j].Path {
				return found[i].Path < found[j].Path
			}
			return found[i].Line < found[j].Line
		})
		if len(found) > limit {
			found = found[:limit]
		}
	}
	return found
}

func (d *Daemon) define(ctx context.Context, req query.Request) query.Response {
	if !req.Partial {
		if err := d.waitSymbols(ctx); err != nil {
			return d.waitErr(err, "symbol index is not ready")
		}
	}
	resp := d.statusResponse(true)
	resp.OK = true
	if strings.TrimSpace(req.Query) == "" {
		return resp
	}
	view := d.store.View()
	matches := symbols.Define(view, req.Query)
	if len(matches) > 1 {
		resp.Ambiguous = refs(view, matches, 0)
		return resp
	}
	resp.Symbols = refs(view, matches, 0)
	return resp
}

func (d *Daemon) callers(ctx context.Context, req query.Request) query.Response {
	if req.Depth < 0 || req.Line < 0 {
		return d.fail("invalid_query", "limit must be at least 1")
	}
	if req.Depth > 2 {
		return d.fail("invalid_query", "depth must be at most 2")
	}
	direction := req.Direction
	if direction == "" {
		direction = "in"
	}
	if direction != "in" && direction != "out" {
		return d.fail("invalid_query", "unknown direction")
	}
	if err := d.waitSymbols(ctx); err != nil {
		return d.waitErr(err, "symbol index is not ready")
	}
	resp := d.statusResponse(true)
	resp.OK = true
	if strings.TrimSpace(req.Query) == "" {
		return resp
	}
	view := d.store.View()
	hits, amb := symbols.Calls(view, req.Query, req.Path, req.Line, direction, req.Depth)
	if len(amb) > 0 {
		resp.Ambiguous = refs(view, amb, 0)
		return resp
	}
	resp.Edges = make([]query.Ref, len(hits))
	for i, hit := range hits {
		resp.Edges[i] = query.Ref{Path: hit.Path, Line: hit.Line, Name: hit.Name, Kind: hit.Kind, Depth: hit.Depth}
	}
	return resp
}

func (d *Daemon) symbolMap(ctx context.Context, req query.Request) query.Response {
	if req.Budget < 0 {
		return d.fail("invalid_query", "limit must be at least 1")
	}
	if err := validateTokenizerSpec(req.Tokenizer); err != nil {
		return d.fail("invalid_query", err.Error())
	}
	tok, err := tokens.Open(req.Tokenizer)
	if err != nil {
		return d.fail("invalid_query", err.Error())
	}
	if err := d.waitSymbols(ctx); err != nil {
		return d.waitErr(err, "symbol index is not ready")
	}
	resp := d.statusResponse(true)
	resp.OK = true
	view := d.store.View()
	lines, syms := symbols.MapSymbolsWith(view, req.Query, req.Budget, tok.Count)
	resp.Lines = lines
	resp.Symbols = refs(view, syms, 0)
	return resp
}

func (d *Daemon) pack(ctx context.Context, req query.Request) query.Response {
	if req.Budget < 0 {
		return d.fail("invalid_query", "tokens must be at least 1")
	}
	if req.Focal < 0 || req.Focal > 100 {
		return d.fail("invalid_query", "focal must be between 0 and 100")
	}
	if err := validateTokenizerSpec(req.Tokenizer); err != nil {
		return d.fail("invalid_query", err.Error())
	}
	tok, err := tokens.Open(req.Tokenizer)
	if err != nil {
		return d.fail("invalid_query", err.Error())
	}
	if !req.Partial {
		if err := d.waitSymbols(ctx); err != nil {
			return d.waitErr(err, "symbol index is not ready")
		}
	} else {
		if err := d.waitReady(ctx); err != nil {
			return d.waitErr(err, "file list is not published")
		}
	}
	resp := d.statusResponse(true)
	resp.OK = true
	view := d.store.View()
	vecHits, vecPartial := d.vectorHits(ctx, req.Query)
	packer := &tokens.Packer{Tokenizer: tok}
	res := packer.Pack(ctx, view, vecHits, req.Query, tokens.PackOpts{
		Root:      d.root,
		Budget:    req.Budget,
		FocalPct:  req.Focal,
		Prune:     req.Prune,
		Tokenizer: tok,
	})
	resp.Partial = resp.Partial || res.Partial || vecPartial
	resp.Pack = packToWire(res)
	return resp
}

func packToWire(res tokens.PackResult) *query.PackResult {
	focal := make([]query.PackFocal, len(res.Focal))
	for i, item := range res.Focal {
		focal[i] = query.PackFocal{
			Path:      item.Path,
			Line:      item.StartLine,
			EndLine:   item.EndLine,
			Kind:      item.Kind,
			Name:      item.Name,
			Tokens:    item.Tokens,
			ChunkHash: item.ChunkHash,
			Code:      item.Code,
		}
	}
	neighbors := make([]query.PackNeighbor, len(res.Neighbors))
	for i, item := range res.Neighbors {
		neighbors[i] = query.PackNeighbor{
			Path: item.Path,
			Line: item.StartLine,
			Kind: item.Kind,
			Sig:  item.Sig,
		}
	}
	peripheral := make([]query.PackPeripheral, len(res.Peripheral))
	for i, item := range res.Peripheral {
		peripheral[i] = query.PackPeripheral{
			Path:    item.Path,
			Symbols: strings.Join(item.Symbols, ";"),
		}
	}
	return &query.PackResult{
		TokensUsed: res.TokensUsed,
		Budget:     res.Budget,
		Tokenizer:  res.Tokenizer,
		Tier1:      res.Tier1,
		Tier2:      res.Tier2,
		Tier3:      res.Tier3,
		Focal:      focal,
		Neighbors:  neighbors,
		Peripheral: peripheral,
	}
}

type vecSource struct{ set *vectors.Set }

func (v vecSource) Dims() int { return v.set.Dims() }

func (v vecSource) Chunks() []tokens.VecChunk {
	recs := v.set.Records()
	out := make([]tokens.VecChunk, len(recs))
	for i, r := range recs {
		out[i] = tokens.VecChunk{
			Hash:      r.Hash,
			FileID:    r.FileID,
			SymbolID:  r.SymbolID,
			StartLine: r.StartLine,
			EndLine:   r.EndLine,
		}
	}
	return out
}

func (v vecSource) Gather(hashes [][32]byte, dtype string) ([]byte, []float32, error) {
	return v.set.Gather(hashes, dtype)
}

func (d *Daemon) activeVectors() (*vectors.Set, string, bool) {
	if !embed.EmbeddingsEnabled() {
		return nil, "", false
	}
	cfg, ok := d.cachedEmbedConfig()
	if !ok {
		d.closeBackend()
		return nil, "", false
	}
	spec, err := embed.Lookup(cfg.Model)
	if err != nil || spec.ID == "none" || spec.Pooling == "" {
		d.closeBackend()
		return nil, "", false
	}
	dims := spec.DefaultDims
	if cfg.Dims > 0 && cfg.Dims <= spec.NativeDims && cfg.Dims%8 == 0 {
		dims = cfg.Dims
	}
	d.mu.Lock()
	set, embedding, unavailable := d.vecs, d.embedding, d.embedUnavailable
	model, width := d.vecModel, d.vecDims
	d.mu.Unlock()
	if set == nil || set.Len() == 0 || model != spec.ID || width != dims {
		return nil, spec.ID, embedding || unavailable
	}
	return set, spec.ID, embedding || unavailable
}

func (d *Daemon) exportTokens(ctx context.Context, req query.Request) query.Response {
	format := req.Format
	if format == "" {
		format = "ids"
	}
	if format != "ids" && format != "vec" {
		return d.fail("invalid_query", "unsupported format: "+format)
	}
	if req.Budget < 0 {
		return d.fail("invalid_query", "tokens must be non-negative")
	}
	if req.Focal < 0 || req.Focal > 100 {
		return d.fail("invalid_query", "focal must be between 0 and 100")
	}
	if req.DType != "" && req.DType != "fp16" && req.DType != "int8" {
		return d.fail("invalid_query", "unsupported dtype: "+req.DType)
	}
	if err := validateTokenizerSpec(req.Tokenizer); err != nil {
		return d.fail("invalid_query", err.Error())
	}
	var tok tokens.Tokenizer
	if format == "ids" {
		var err error
		tok, err = tokens.Open(req.Tokenizer)
		if err != nil {
			return d.fail("invalid_query", err.Error())
		}
	}
	if !req.Partial {
		if err := d.waitSymbols(ctx); err != nil {
			return d.waitErr(err, "symbol index is not ready")
		}
	} else {
		if err := d.waitReady(ctx); err != nil {
			return d.waitErr(err, "file list is not published")
		}
	}
	resp := d.statusResponse(true)
	resp.OK = true
	view := d.store.View()

	if format == "vec" {
		vecSet, vecModel, embedding := d.activeVectors()
		var vecHits []tokens.VectorHit
		vecPartial := true
		if vecSet != nil && vecSet.Len() > 0 && strings.TrimSpace(req.Query) != "" {
			vecHits, vecPartial = d.vectorHits(ctx, req.Query)
		}
		var src tokens.VectorSource
		if vecSet != nil {
			src = vecSource{vecSet}
		}
		res, err := (&tokens.TokenExporter{}).Export(ctx, view, vecHits, req.Query, tokens.ExportOpts{
			Root:     d.root,
			Format:   "vec",
			DType:    req.DType,
			Budget:   req.Budget,
			FocalPct: req.Focal,
			Vectors:  src,
			Model:    vecModel,
		})
		if err != nil {
			return d.fail("invalid_query", err.Error())
		}
		resp.Partial = resp.Partial || res.Partial || vecPartial || embedding
		resp.Tokens = &query.TokensResult{
			Format:     res.Format,
			Model:      res.Model,
			DType:      res.DType,
			Shape:      res.Shape,
			Budget:     res.Budget,
			TokensUsed: res.TokensUsed,
			Spans:      toQuerySpans(res.Spans),
			Tensor:     res.Tensor,
			Scales:     res.Scales,
		}
		if d.needsTensorSpill(resp) {
			if err := d.spillVecResponse(&resp, res.Tensor); err != nil {
				return d.fail("io_error", err.Error())
			}
		}
		return resp
	}

	exp := &tokens.TokenExporter{Tokenizer: tok}
	res, err := exp.Export(ctx, view, nil, req.Query, tokens.ExportOpts{
		Root:      d.root,
		Format:    format,
		DType:     req.DType,
		Budget:    req.Budget,
		FocalPct:  req.Focal,
		Prune:     req.Prune,
		Tokenizer: tok,
	})
	if err != nil {
		return d.fail("invalid_query", err.Error())
	}
	resp.Partial = resp.Partial || res.Partial
	resp.Tokens = &query.TokensResult{
		Format:     res.Format,
		Tokenizer:  res.Tokenizer,
		Budget:     res.Budget,
		TokensUsed: res.TokensUsed,
		IDs:        res.IDs,
		Spans:      toQuerySpans(res.Spans),
	}
	return resp
}

func toQuerySpans(src []tokens.TokenSpan) []query.TokenSpan {
	spans := make([]query.TokenSpan, len(src))
	for i, sp := range src {
		spans[i] = query.TokenSpan{
			Tier:       sp.Tier,
			SymbolID:   sp.SymbolID,
			Path:       sp.Path,
			StartLine:  sp.StartLine,
			EndLine:    sp.EndLine,
			StartToken: sp.StartToken,
			EndToken:   sp.EndToken,
			ChunkHash:  sp.ChunkHash,
		}
	}
	return spans
}

func validateTokenizerSpec(spec string) error {
	switch spec {
	case "", "o200k_base", "cl100k_base":
		return nil
	default:
		if !filepath.IsAbs(spec) {
			return fmt.Errorf("tokenizer path must be absolute")
		}
		if hasDotDot(spec) {
			return fmt.Errorf("tokenizer path cannot contain ..")
		}
		return nil
	}
}

func (d *Daemon) waitSymbols(ctx context.Context) error {
	return d.waitSearch(ctx, false)
}

func (d *Daemon) waitErr(err error, notReady string) query.Response {
	if errors.Is(err, errNotReady) {
		return d.fail("not_ready", notReady)
	}
	return d.fail("cancelled", "request cancelled")
}

func refs(view *store.Snapshot, syms []store.Symbol, depth int) []query.Ref {
	paths := map[uint32]string{}
	for _, file := range view.Files {
		paths[file.ID] = file.Path
	}
	out := make([]query.Ref, len(syms))
	for i, sym := range syms {
		out[i] = query.Ref{
			Path: paths[sym.FileID], Line: sym.StartLine, Kind: sym.Kind, Name: sym.Name, Sig: sym.Sig, Depth: depth,
		}
	}
	return out
}

func extensions(files []index.File) []string {
	seen := map[string]bool{}
	var out []string
	for _, file := range files {
		ext := strings.ToLower(filepath.Ext(file.Path))
		if ext == "" || seen[ext] {
			continue
		}
		seen[ext] = true
		out = append(out, ext)
	}
	return out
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

func ensureDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is a symlink", filepath.Base(dir))
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), dir)
	defer f.Close()
	if err := f.Chmod(0o700); err != nil {
		return err
	}
	return stateDirMatches(f, dir)
}

func ensureStateDir(root string) (string, error) {
	dir := filepath.Join(root, ".phonon")
	if err := ensureDir(dir); err != nil {
		return "", err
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
		return fmt.Errorf(".phonon is a symlink")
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

const embedBatchSize = 16

func (d *Daemon) markEmbed(fileID uint32) {
	if fileID == 0 {
		return
	}
	d.mu.Lock()
	d.embedDirty[fileID] = true
	d.mu.Unlock()
	select {
	case d.embedKick <- struct{}{}:
	default:
	}
}

func (d *Daemon) requeueEmbed(dirty map[uint32]bool) {
	d.mu.Lock()
	if dirty == nil {
		d.embedFull = true
	} else {
		for id := range dirty {
			d.embedDirty[id] = true
		}
	}
	d.mu.Unlock()
	select {
	case d.embedKick <- struct{}{}:
	default:
	}
}

func (d *Daemon) embedLoop(ctx context.Context) {
	var timer *time.Timer
	var fire <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.embedKick:
			if timer == nil {
				timer = time.NewTimer(d.embedQuiet)
				fire = timer.C
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(d.embedQuiet)
			}
		case <-fire:
			timer = nil
			fire = nil
			d.mu.Lock()
			full := d.embedFull
			d.embedFull = false
			dirty := d.embedDirty
			d.embedDirty = map[uint32]bool{}
			d.mu.Unlock()
			if full {
				d.embedPass(ctx, nil)
			} else if len(dirty) > 0 {
				d.embedPass(ctx, dirty)
			}
		}
	}
}

func (d *Daemon) embedPass(ctx context.Context, dirty map[uint32]bool) {
	d.embedRun.Lock()
	defer d.embedRun.Unlock()
	if ctx.Err() != nil || !embed.EmbeddingsEnabled() {
		return
	}
	cfg, ok := d.cachedEmbedConfig()
	if !ok {
		d.closeBackend()
		d.mu.Lock()
		d.embedUnavailable = false
		d.mu.Unlock()
		return
	}
	spec, err := embed.Lookup(cfg.Model)
	if err != nil || spec.ID == "none" || spec.Pooling == "" {
		d.closeBackend()
		d.mu.Lock()
		d.embedUnavailable = false
		d.mu.Unlock()
		return
	}
	dims := spec.DefaultDims
	if cfg.Dims > 0 && cfg.Dims <= spec.NativeDims && cfg.Dims%8 == 0 {
		dims = cfg.Dims
		spec.DefaultDims = dims
	}
	if dims <= 0 || dims%8 != 0 {
		d.mu.Lock()
		d.embedUnavailable = true
		d.mu.Unlock()
		return
	}
	if dir, err := embed.CacheDir(); err == nil {
		if active, _ := embed.DownloadStatus(dir, spec.ID); active {
			d.requeueEmbed(dirty)
			return
		}
	}
	var vecPath string
	if d.snapDir != "" {
		vecPath = filepath.Join(d.snapDir, "vectors.bin")
	}
	d.mu.Lock()
	cur := d.vecs
	sameSpace := cur != nil && d.vecModel == spec.ID && d.vecDims == dims
	d.mu.Unlock()
	onDisk := sameSpace && vecPath != ""
	if !sameSpace {
		var loaded bool
		if vecPath != "" {
			cur, loaded = vectors.Load(vecPath, spec.ID, dims)
			onDisk = loaded
		}
		if !loaded {
			cur = vectors.New(spec.ID, dims)
			dirty = nil
		}
	}

	view := d.store.View()
	fileByID := make(map[uint32]store.FileRecord, len(view.Files))
	for _, f := range view.Files {
		fileByID[f.ID] = f
	}
	var targets []store.FileRecord
	var deleted []uint32
	if dirty == nil {
		for _, f := range view.Files {
			if f.Hash != nil {
				targets = append(targets, f)
			}
		}
		for _, id := range cur.FileIDs() {
			if f, ok := fileByID[id]; !ok || f.Hash == nil {
				deleted = append(deleted, id)
			}
		}
	} else {
		for id := range dirty {
			if f, ok := fileByID[id]; ok && f.Hash != nil {
				targets = append(targets, f)
			} else {
				deleted = append(deleted, id)
			}
		}
	}
	targetSet := make(map[uint32]bool, len(targets))
	for _, f := range targets {
		targetSet[f.ID] = true
	}
	symsByFile := make(map[uint32][]store.Symbol, len(targets))
	for _, sym := range view.Symbols {
		if targetSet[sym.FileID] {
			symsByFile[sym.FileID] = append(symsByFile[sym.FileID], sym)
		}
	}

	type pendingItem struct {
		fileID uint32
		idx    int
		text   string
	}
	count := tokens.Default().Count
	updatedFiles := make(map[uint32][]vectors.Entry, len(targets))
	var missing []pendingItem
	reused := 0
	totalChunks := 0
	for _, file := range targets {
		body, readErr := index.Contents(d.root, file.Path)
		if readErr != nil {
			if os.IsNotExist(readErr) {
				deleted = append(deleted, file.ID)
			} else {
				d.logError("embed_read", file.Path, readErr)
			}
			continue
		}
		chunks := vectors.Chunks(spec, file.ID, file.Path, body, symsByFile[file.ID], count)
		entries := make([]vectors.Entry, len(chunks))
		for i, c := range chunks {
			entries[i].Record = vectors.Record{
				Hash:      c.Hash,
				FileID:    file.ID,
				SymbolID:  c.SymbolID,
				StartLine: uint32(c.StartLine),
				EndLine:   uint32(c.EndLine),
				Tokens:    uint32(c.Tokens),
			}
			if cur.Has(c.Hash) {
				reused++
			} else {
				missing = append(missing, pendingItem{fileID: file.ID, idx: i, text: c.Text})
			}
		}
		updatedFiles[file.ID] = entries
		totalChunks += len(chunks)
	}

	t0 := time.Now()
	if len(missing) > 0 {
		backend, err := d.session(spec)
		if err != nil {
			d.logf("WARN stage=embed err=%v", err)
			d.mu.Lock()
			d.embedding = false
			d.embedUnavailable = true
			d.mu.Unlock()
			return
		}
		d.mu.Lock()
		d.embedding = true
		d.embedUnavailable = false
		d.chunksDone = reused
		d.chunksTotal = totalChunks
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			d.embedding = false
			d.mu.Unlock()
		}()
		texts := make([]string, 0, embedBatchSize)
		for i := 0; i < len(missing); i += embedBatchSize {
			if ctx.Err() != nil {
				return
			}
			batch := missing[i:min(i+embedBatchSize, len(missing))]
			texts = texts[:0]
			for _, item := range batch {
				texts = append(texts, item.text)
			}
			vecs, err := backend.Embed(ctx, texts)
			badWidth := -1
			if err == nil && len(vecs) == len(batch) {
				for _, v := range vecs {
					if len(v) != dims {
						badWidth = len(v)
						break
					}
				}
			}
			if err != nil || len(vecs) != len(batch) || badWidth >= 0 {
				if ctx.Err() == nil {
					switch {
					case err != nil:
						d.logf("WARN stage=embed err=%v", err)
					case badWidth >= 0:
						d.logf("WARN stage=embed err=bad_width got=%d want=%d", badWidth, dims)
					default:
						d.logf("WARN stage=embed err=short_batch got=%d want=%d", len(vecs), len(batch))
					}
					d.mu.Lock()
					d.embedUnavailable = true
					d.mu.Unlock()
				}
				return
			}
			for j, item := range batch {
				updatedFiles[item.fileID][item.idx].Vec = vecs[j]
			}
			d.mu.Lock()
			d.chunksDone += len(batch)
			d.mu.Unlock()
		}
	}

	next := cur.Swap(vectors.Update{Files: updatedFiles, Deleted: deleted})
	if vecPath != "" && (!onDisk || !next.Equal(cur)) {
		if err := next.Save(vecPath); err != nil {
			d.logError("vectors_save", vecPath, err)
			d.mu.Lock()
			d.embedding = false
			d.embedUnavailable = true
			d.mu.Unlock()
			return
		}
	}
	durMs := time.Since(t0).Milliseconds()
	d.mu.Lock()
	d.vecs = next
	d.vecModel = spec.ID
	d.vecDims = dims
	d.embedding = false
	d.embedUnavailable = false
	d.filesEmbedded = next.Files()
	d.chunksEmbedded = next.Len()
	if len(missing) > 0 {
		d.embedMs = durMs
	}
	d.mu.Unlock()
	d.logf("INFO phase=embedding duration_ms=%d files=%d chunks=%d embedded=%d reused=%d",
		durMs, next.Files(), next.Len(), len(missing), reused)
}
