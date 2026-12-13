package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"phonon/internal/embed"
	"phonon/internal/mcp"
	"phonon/internal/query"
	"phonon/internal/store"
	"phonon/internal/symbols"
	"phonon/internal/tokens"
	"phonon/internal/vectors"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "phonon-daemon-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("PHONON_CONFIG_DIR", filepath.Join(dir, "config"))
	os.Setenv("PHONON_CACHE_DIR", filepath.Join(dir, "cache"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestFindAfterBuild(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp := d.Handle(t.Context(), query.Request{Op: "find", Query: "alpha", Limit: 10})
	if !resp.OK {
		t.Fatalf("%+v", resp.Error)
	}
	if resp.Status.Phase != "ready" {
		t.Fatalf("phase %s", resp.Status.Phase)
	}
	if resp.Status.Message != "Index ready." {
		t.Fatalf("message %q", resp.Status.Message)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].Path != "alpha.go" || resp.Hits[0].Kind != "path" {
		t.Fatalf("%+v", resp.Hits)
	}
}

func TestStatusReportsLivePrefetch(t *testing.T) {
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "")

	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	cache, err := embed.CacheDir()
	if err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(cache, "models")
	if err := os.MkdirAll(models, 0o755); err != nil {
		t.Fatal(err)
	}
	release, err := embed.HoldLock(cache, "gemma2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		release()
		os.Remove(filepath.Join(models, "gemma2.progress"))
		if path, err := embed.ConfigPath(); err == nil {
			os.Remove(path)
		}
	})
	if err := os.WriteFile(filepath.Join(models, "gemma2.progress"), []byte("40"), 0o644); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := d.Handle(t.Context(), query.Request{Op: "status"})
	if embed.EmbeddingsEnabled() {
		if !st.OK || st.Status.Message != "Index ready. Downloading gemma2 (40%)." {
			t.Fatalf("%+v", st.Status)
		}
		if st.Status.Model != "gemma2" || st.Status.Accelerator != "auto" {
			t.Fatalf("%+v", st.Status)
		}
	} else if !st.OK || st.Status.Message != "Index ready." || st.Status.Model != "" || st.Status.Accelerator != "" {
		t.Fatalf("noembed %+v", st.Status)
	}
	raw, err := json.Marshal(st.Status)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"filesEmbedded", "chunksEmbedded", "embedMs"} {
		if bytes.Contains(raw, []byte(gone)) {
			t.Fatalf("zero field %s in %s", gone, raw)
		}
	}
	found := d.Handle(t.Context(), query.Request{Op: "find", Query: "alpha", Limit: 10})
	if !found.OK || len(found.Hits) != 1 {
		t.Fatalf("find %+v %+v", found.Error, found.Hits)
	}
	searched := d.Handle(t.Context(), query.Request{Op: "search", Query: "Hello", Limit: 10})
	if !searched.OK || len(searched.Hits) == 0 {
		t.Fatalf("search %+v hits %d", searched.Error, len(searched.Hits))
	}

	if err := embed.SaveConfig(embed.Config{Model: "none", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	st = d.Handle(t.Context(), query.Request{Op: "status"})
	if st.Status.Message != "Index ready." || st.Status.Model != "" || st.Status.Accelerator != "" {
		t.Fatalf("none %+v", st.Status)
	}
}

func TestStatusDropsStaleModelCache(t *testing.T) {
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "")
	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, t.TempDir())
	st := d.Handle(t.Context(), query.Request{Op: "status"})
	if embed.EmbeddingsEnabled() {
		if st.Status.Model != "gemma2" {
			t.Fatalf("%+v", st.Status)
		}
		t.Setenv("PHONON_MODEL", "qwen3")
		st = d.Handle(t.Context(), query.Request{Op: "status"})
		if st.Status.Model != "qwen3" {
			t.Fatalf("env %+v", st.Status)
		}
	}
	path, err := embed.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PHONON_MODEL", "")
	st = d.Handle(t.Context(), query.Request{Op: "status"})
	if st.Status.Model != "" || st.Status.Accelerator != "" {
		t.Fatalf("deleted %+v", st.Status)
	}
}

func TestFindBeforeBuildIsNotReady(t *testing.T) {
	d := mustDaemon(t, t.TempDir())
	d.wait = 20 * time.Millisecond
	resp := d.Handle(context.Background(), query.Request{Op: "find", Query: "a", Limit: 10})
	if resp.OK || resp.Error == nil || resp.Error.Code != "not_ready" {
		t.Fatalf("%+v", resp.Error)
	}
}

func TestDotDotPathDoesNotLeaveRoot(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(filepath.Dir(root), "secret.txt")
	if err := os.WriteFile(outside, []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(outside) })
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp := d.Handle(t.Context(), query.Request{Op: "find", Query: "secret", Path: "../secret.txt", Limit: 10})
	if resp.OK || resp.Error == nil || resp.Error.Code != "invalid_query" {
		t.Fatalf("%+v", resp)
	}
	for _, hit := range resp.Hits {
		if hit.Path == "../secret.txt" || hit.Path == "secret.txt" {
			t.Fatalf("escaped hit %+v", hit)
		}
	}
}

func TestConcurrentFindDuringSwap(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			resp := d.Handle(context.Background(), query.Request{Op: "find", Query: "a", Limit: 10})
			if !resp.OK {
				t.Errorf("find: %+v", resp.Error)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			d.apply(store.Update{Upserts: []store.Input{{Path: "a.go", Size: int64(i + 1), Hash: []byte{byte(i)}}}})
		}
	}()
	wg.Wait()
}

func TestSocketModeAndRoundTrip(t *testing.T) {
	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- Serve(ctx, root) }()
	sock := filepath.Join(root, ".phonon", "daemon.sock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		select {
		case err := <-errc:
			t.Fatalf("daemon exited before the socket appeared: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("socket did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}
	info, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %o", info.Mode().Perm())
	}
	resp, err := query.Call(root, query.Request{Op: "find", Query: "alpha", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.OK || len(resp.Hits) != 1 || resp.Hits[0].Path != "alpha.go" {
		t.Fatalf("%+v", resp)
	}
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

func TestWatchPicksUpNewFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(root, "beta.go"), []byte("package beta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		resp := d.Handle(context.Background(), query.Request{Op: "find", Query: "beta", Limit: 10})
		if resp.OK && len(resp.Hits) == 1 && resp.Hits[0].Path == "beta.go" {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("watch did not list beta.go")
}

func TestSearchFindsLiteralAndEmptyResult(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\nvar hmac = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp := d.Handle(t.Context(), query.Request{Op: "search", Query: "hmac"})
	if !resp.OK || resp.Partial || resp.Scanned {
		t.Fatalf("%+v %s", resp.Error, resp.Status.Message)
	}
	if resp.Status.Phase != "ready" || resp.Status.Message != "Index ready." {
		t.Fatalf("%s %s", resp.Status.Phase, resp.Status.Message)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].Path != "alpha.go" || resp.Hits[0].Line != 2 || resp.Hits[0].Mid != "hmac" || !resp.Hits[0].Def {
		t.Fatalf("%+v", resp.Hits)
	}
	empty := d.Handle(t.Context(), query.Request{Op: "search", Query: "missing"})
	if !empty.OK || len(empty.Hits) != 0 {
		t.Fatalf("%+v", empty)
	}
}

func TestSearchCancelledBeforeFileList(t *testing.T) {
	d := mustDaemon(t, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resp := d.Handle(ctx, query.Request{Op: "search", Query: "a"})
	if resp.OK || resp.Error == nil || resp.Error.Code != "cancelled" {
		t.Fatalf("%+v", resp.Error)
	}
}

func TestSecondBuildReusesUnchangedFile(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "a.go")
	edit := filepath.Join(root, "b.go")
	if err := os.WriteFile(keep, []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(edit, []byte("package b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first := mustDaemon(t, root)
	if err := first.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := fileByPath(t, first.store.View(), "a.go")
	if err := os.Chmod(keep, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(keep, 0o644) })
	if f, err := os.Open(keep); err == nil {
		f.Close()
		t.Skip("mode 0 file is still readable")
	}
	nextBody := []byte("package b\n\n")
	if err := os.WriteFile(edit, nextBody, 0o644); err != nil {
		t.Fatal(err)
	}
	second := mustDaemon(t, root)
	if err := second.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	if second.errors != 0 {
		t.Fatalf("errors = %d", second.errors)
	}
	kept := fileByPath(t, second.store.View(), "a.go")
	if kept.ID != before.ID || !bytes.Equal(kept.Hash, before.Hash) {
		t.Fatalf("unchanged file id=%d hash=%x, was id=%d hash=%x", kept.ID, kept.Hash, before.ID, before.Hash)
	}
	changed := fileByPath(t, second.store.View(), "b.go")
	sum := sha256.Sum256(nextBody)
	if changed.ID != fileByPath(t, first.store.View(), "b.go").ID || !bytes.Equal(changed.Hash, sum[:]) {
		t.Fatalf("changed file id=%d hash=%x", changed.ID, changed.Hash)
	}
}

func TestSecondBuildDetectsSameSizeEdit(t *testing.T) {
	root := t.TempDir()
	edit := filepath.Join(root, "same.go")
	if err := os.WriteFile(edit, []byte("package a\nvar foo = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first := mustDaemon(t, root)
	if err := first.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	nextBody := []byte("package a\nvar bar = 1\n")
	if err := os.WriteFile(edit, nextBody, 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(edit, future, future); err != nil {
		t.Fatal(err)
	}
	second := mustDaemon(t, root)
	if err := second.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	bar := second.Handle(t.Context(), query.Request{Op: "search", Query: "bar"})
	if !bar.OK || len(bar.Hits) != 1 {
		t.Fatalf("expected bar after same-size edit, got %+v", bar)
	}
	foo := second.Handle(t.Context(), query.Request{Op: "search", Query: "foo"})
	if !foo.OK || len(foo.Hits) != 0 {
		t.Fatalf("expected stale foo removed, got %+v", foo)
	}
}

func TestBadSnapshotIsRebuilt(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(root, ".phonon", "snapshot")
	if err := os.MkdirAll(snap, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, "manifest.gob"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp := d.Handle(t.Context(), query.Request{Op: "find", Query: "alpha", Limit: 10})
	if !resp.OK || len(resp.Hits) != 1 || resp.Hits[0].Path != "alpha.go" {
		t.Fatalf("%+v", resp)
	}
	loaded := store.New()
	if !loaded.Load(snap) {
		t.Fatal("rebuilt snapshot did not load")
	}
	if got := loaded.View().Files; len(got) != 1 || got[0].Path != "alpha.go" {
		t.Fatalf("%+v", loaded.View().Files)
	}
}

func TestServeRefusesSymlinkedStateDir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(outside, "marker")
	if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".phonon")); err != nil {
		t.Fatal(err)
	}
	if err := Serve(t.Context(), root); err == nil {
		t.Fatal("symlink state dir was accepted")
	}
	info, err := os.Lstat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("outside mode %o", info.Mode().Perm())
	}
	if _, err := os.Lstat(filepath.Join(outside, "daemon.sock")); !os.IsNotExist(err) {
		t.Fatal("socket was created outside the root")
	}
	if _, err := os.Lstat(filepath.Join(outside, "daemon.pid")); !os.IsNotExist(err) {
		t.Fatal("pid was written outside the root")
	}
	body, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "keep" {
		t.Fatalf("marker %q", body)
	}
}

func TestPidSymlinkIsNotFollowed(t *testing.T) {
	root := shortRoot(t)
	if err := os.Mkdir(filepath.Join(root, ".phonon"), 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(root, "victim.txt")
	const secret = "SECRET-DATA-DO-NOT-LOSE"
	if err := os.WriteFile(victim, []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(root, ".phonon", "daemon.pid")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- Serve(ctx, root) }()
	sock := filepath.Join(root, ".phonon", "daemon.sock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		select {
		case err := <-errc:
			t.Fatalf("daemon exited before the socket appeared: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("socket did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}
	body, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != secret {
		t.Fatalf("victim changed to %q", body)
	}
	pidInfo, err := os.Lstat(filepath.Join(root, ".phonon", "daemon.pid"))
	if err != nil {
		t.Fatal(err)
	}
	if pidInfo.Mode()&os.ModeSymlink != 0 {
		t.Fatal("pid file is still a symlink")
	}
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

func fileByPath(t *testing.T, view *store.Snapshot, path string) store.FileRecord {
	t.Helper()
	for _, rec := range view.Files {
		if rec.Path == path {
			return rec
		}
	}
	t.Fatalf("missing %s", path)
	return store.FileRecord{}
}

func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ce")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestGrammarFailureKeepsSearchAndOutlinesJava(t *testing.T) {
	root := t.TempDir()
	body := "public class Hello {\n    public void greet() { foo(); }\n}\n"
	if err := os.WriteFile(filepath.Join(root, "Hello.java"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	d.cache = failJava{}
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	found := d.Handle(t.Context(), query.Request{Op: "search", Query: "foo"})
	if !found.OK || found.Partial || len(found.Hits) != 1 {
		t.Fatalf("%+v %s", found.Error, found.Status.Message)
	}
	if !strings.Contains(found.Status.Message, "java grammar unavailable; names in that language use the line outline.") {
		t.Fatalf("message %q", found.Status.Message)
	}
	def := d.Handle(t.Context(), query.Request{Op: "define", Query: "Hello"})
	if !def.OK || len(def.Symbols) != 1 || def.Symbols[0].Kind != "class" || def.Symbols[0].Path != "Hello.java" {
		t.Fatalf("%+v", def.Symbols)
	}
	for _, edge := range d.store.View().Edges {
		if edge.Kind == "calls" {
			t.Fatalf("call edge %+v", edge)
		}
	}
}

func TestParserPanicDoesNotOutline(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("func Foo() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	d.cache = panicParse{}
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	if d.errors == 0 {
		t.Fatal("expected an indexer error")
	}
	for _, sym := range d.store.View().Symbols {
		if sym.Name == "Foo" {
			t.Fatalf("regex outline ran after panic: %+v", sym)
		}
	}
	found := d.Handle(t.Context(), query.Request{Op: "search", Query: "Foo"})
	if !found.OK || len(found.Hits) != 1 {
		t.Fatalf("%+v", found)
	}
}

func TestDefineCallersAndSymbolFind(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\nfunc Foo() {}\nfunc Bar() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	def := d.Handle(t.Context(), query.Request{Op: "define", Query: "Foo"})
	if !def.OK || def.Partial || len(def.Symbols) != 1 || def.Symbols[0].Kind != "func" || def.Symbols[0].Line != 2 {
		t.Fatalf("%+v partial %v", def.Symbols, def.Partial)
	}
	found := d.Handle(t.Context(), query.Request{Op: "find", Query: "Foo", Scope: "symbol", Limit: 10})
	if !found.OK || len(found.Hits) != 1 || found.Hits[0].Kind != "func" || found.Hits[0].Line != 2 {
		t.Fatalf("%+v", found.Hits)
	}
	d.store.Swap(store.Update{Phase: "symbols"})
	partial := d.Handle(t.Context(), query.Request{Op: "define", Query: "Foo"})
	if !partial.OK || !partial.Partial || len(partial.Symbols) != 1 {
		t.Fatalf("%+v", partial)
	}
	deep := d.Handle(t.Context(), query.Request{Op: "callers", Query: "Foo", Depth: 3})
	if deep.OK || deep.Error == nil || deep.Error.Code != "invalid_query" {
		t.Fatalf("%+v", deep.Error)
	}
}

func TestMCPCallDuringSymbols(t *testing.T) {
	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\nfunc Foo() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go d.Serve(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for {
		st := d.Handle(ctx, query.Request{Op: "status"})
		if st.OK && st.Status.Phase == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("phase %s %s", st.Status.Phase, st.Status.Message)
		}
		time.Sleep(10 * time.Millisecond)
	}
	serverIn, clientWrite := io.Pipe()
	clientRead, serverOut := io.Pipe()
	go mcp.Serve(ctx, root, serverIn, serverOut)
	resp := make(chan map[string]any, 8)
	go func() {
		sc := bufio.NewScanner(clientRead)
		for sc.Scan() {
			var msg map[string]any
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			if _, ok := msg["id"]; ok {
				resp <- msg
			}
		}
	}()
	call := func(id int, method string, params any) map[string]any {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := clientWrite.Write(append(body, '\n')); err != nil {
			t.Fatal(err)
		}
		select {
		case msg := <-resp:
			return msg
		case <-time.After(2 * time.Second):
			t.Fatalf("timeout %s", method)
		}
		return nil
	}
	call(1, "initialize", map[string]any{"protocolVersion": "2025-03-26"})
	d.store.Swap(store.Update{Phase: "symbols"})
	msg := call(2, "tools/call", map[string]any{"name": "status"})
	result, _ := msg["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("%+v", msg)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "message: Search ready. Symbols") {
		t.Fatalf("%s", text)
	}
	clientWrite.Close()
}

type failJava struct{}

func (failJava) Start([]string) {}

func (failJava) Finish(context.Context) []string { return []string{"java"} }

func (failJava) Downloading() string { return "" }

func (failJava) Extract(string, []byte) (string, []symbols.Capture, error) {
	return "regex", nil, nil
}

type panicParse struct{}

func (panicParse) Start([]string) {}

func (panicParse) Finish(context.Context) []string { return nil }

func (panicParse) Downloading() string { return "" }

func (panicParse) Extract(string, []byte) (string, []symbols.Capture, error) {
	panic("parser")
}

func mustDaemon(t *testing.T, root string) *Daemon {
	t.Helper()
	d, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.bg.Wait() })
	return d
}

// countingBackend records every input and can hold Embed until release is closed.
type countingBackend struct {
	embed.Backend
	mu       sync.Mutex
	inputs   []string
	maxBatch int
	release  chan struct{}
}

func (b *countingBackend) Embed(ctx context.Context, in []string) ([][]float32, error) {
	if b.release != nil {
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	b.mu.Lock()
	b.inputs = append(b.inputs, in...)
	if len(in) > b.maxBatch {
		b.maxBatch = len(in)
	}
	b.mu.Unlock()
	return b.Backend.Embed(ctx, in)
}

func (b *countingBackend) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.inputs
	b.inputs = nil
	return out
}

func embedDaemon(t *testing.T, root string, fake *countingBackend) *Daemon {
	t.Helper()
	d := mustDaemon(t, root)
	d.embedQuiet = 20 * time.Millisecond
	d.openBackend = func(spec embed.ModelSpec) (embed.Backend, error) {
		inner, err := embed.NewFakeBackend(spec)
		fake.Backend = inner
		return fake, err
	}
	return d
}

func TestEmbeddingPhase(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		t.Skip("noembed build")
	}
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "")
	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.go", "package a\n\nfunc Alpha() int {\n\treturn 1\n}\n")
	write("b.go", "package a\n\nfunc Beta() int {\n\treturn 2\n}\n")

	// While the backend is held, status reports the embedding phase and symbol queries answer.
	fake := &countingBackend{release: make(chan struct{})}
	d := embedDaemon(t, root, fake)
	built := make(chan error, 1)
	go func() { built <- d.Build(t.Context()) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := d.Handle(t.Context(), query.Request{Op: "status"})
		if st.Status.Phase == "embedding" {
			if !strings.HasPrefix(st.Status.Message, "Symbols ready. Embeddings 0/") {
				t.Fatalf("message %q", st.Status.Message)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never saw embedding phase: %+v", st.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if def := d.Handle(t.Context(), query.Request{Op: "define", Query: "Alpha", Limit: 10}); !def.OK || len(def.Symbols) == 0 {
		t.Fatalf("define during embedding %+v", def)
	}
	close(fake.release)
	if err := <-built; err != nil {
		t.Fatal(err)
	}
	st := d.Handle(t.Context(), query.Request{Op: "status"})
	if st.Status.Phase != "ready" || st.Status.Message != "Index ready." || st.Status.FilesEmbedded != 2 || st.Status.ChunksEmbedded < 2 {
		t.Fatalf("after pass %+v", st.Status)
	}
	raw, err := json.Marshal(st.Status)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"filesEmbedded"`, `"chunksEmbedded"`} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Fatalf("missing %s in %s", want, raw)
		}
	}
	if first := fake.take(); len(first) != st.Status.ChunksEmbedded {
		t.Fatalf("embedded %d inputs for %d chunks", len(first), st.Status.ChunksEmbedded)
	}
	vecPath := filepath.Join(root, ".phonon", "snapshot", "vectors.bin")
	if _, err := os.Stat(vecPath); err != nil {
		t.Fatal(err)
	}

	// Editing a.go re-embeds only a.go after the quiet window.
	write("a.go", "package a\n\nfunc Alpha() int {\n\treturn 3\n}\n")
	d.applyPath(filepath.Join(root, "a.go"))
	var again []string
	for deadline := time.Now().Add(5 * time.Second); len(again) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		again = fake.take()
	}
	if len(again) == 0 {
		t.Fatal("edit was not re-embedded")
	}
	for _, in := range again {
		if !strings.Contains(in, "a.go") || strings.Contains(in, "b.go") {
			t.Fatalf("re-embedded %q", in)
		}
	}

	// A restarted daemon reuses every chunk from vectors.bin.
	waitIdle(t, d)
	if vset, ok := vectors.Load(vecPath, "gemma2", 256); !ok || vset.Len() != 2 {
		t.Fatalf("before restart vectors.Load ok=%v set=%v", ok, vset)
	}
	fake2 := &countingBackend{}
	d2 := embedDaemon(t, root, fake2)
	if err := d2.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fake2.take(); len(got) != 0 {
		logRaw, _ := os.ReadFile(filepath.Join(root, ".phonon", "daemon.log"))
		t.Fatalf("restart re-embedded %d chunks (%q)\nlog:\n%s", len(got), got, logRaw)
	}
	if st := d2.Handle(t.Context(), query.Request{Op: "status"}); st.Status.FilesEmbedded != 2 {
		t.Fatalf("restart %+v", st.Status)
	}

	// Deleting b.go drops it from vectors.bin after the quiet window.
	if err := os.Remove(filepath.Join(root, "b.go")); err != nil {
		t.Fatal(err)
	}
	d2.applyPath(filepath.Join(root, "b.go"))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if st := d2.Handle(t.Context(), query.Request{Op: "status"}); st.Status.FilesEmbedded == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deleted file did not leave vectors")
		}
	}
	waitIdle(t, d2)
	reloaded, ok := vectors.Load(vecPath, "gemma2", 256)
	if !ok || reloaded.Files() != 1 {
		t.Fatalf("reloaded ok=%v files=%d", ok, func() int {
			if reloaded == nil {
				return -1
			}
			return reloaded.Files()
		}())
	}
}

func TestEmbeddingBatchSize(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		t.Skip("noembed build")
	}
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "")
	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	var b strings.Builder
	b.WriteString("package a\n\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&b, "func Fn%d() int {\n", i)
		for j := 0; j < 110; j++ {
			fmt.Fprintf(&b, "\t// line %d\n", j)
		}
		fmt.Fprintf(&b, "\treturn %d\n}\n\n", i)
	}
	if err := os.WriteFile(filepath.Join(root, "many.go"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &countingBackend{}
	d := embedDaemon(t, root, fake)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := d.Handle(t.Context(), query.Request{Op: "status"}); st.Status.ChunksEmbedded <= embedBatchSize {
		t.Fatalf("expected > %d chunks, got %+v", embedBatchSize, st.Status)
	}
	fake.mu.Lock()
	maxBatch := fake.maxBatch
	fake.mu.Unlock()
	if maxBatch != embedBatchSize {
		t.Fatalf("maxBatch = %d, want %d", maxBatch, embedBatchSize)
	}
}

func TestBuildRejectsSymlinkSnapshotDir(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	state := filepath.Join(root, ".phonon")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(state, "snapshot")); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err == nil {
		t.Fatal("Build accepted symlinked snapshot directory")
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 0 {
		t.Fatalf("symlink target modified: entries=%v err=%v", entries, err)
	}
}

func TestPrefetchReleaseTriggersEmbed(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		t.Skip("noembed build")
	}
	t.Run("unavailable_backend", func(t *testing.T) {
		dirs := t.TempDir()
		t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
		t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
		t.Setenv("PHONON_MODEL", "")
		if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
			t.Fatal(err)
		}
		cache, err := embed.CacheDir()
		if err != nil {
			t.Fatal(err)
		}
		models := filepath.Join(cache, "models")
		if err := os.MkdirAll(models, 0o755); err != nil {
			t.Fatal(err)
		}
		release, err := embed.HoldLock(cache, "gemma2")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { release() })
		if err := os.WriteFile(filepath.Join(models, "gemma2.progress"), []byte("40"), 0o644); err != nil {
			t.Fatal(err)
		}

		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\nfunc A() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		d := mustDaemon(t, root)
		d.embedQuiet = 20 * time.Millisecond
		if err := d.Build(t.Context()); err != nil {
			t.Fatal(err)
		}
		st := d.Handle(t.Context(), query.Request{Op: "status"})
		if st.Status.Message != "Index ready. Downloading gemma2 (40%)." {
			t.Fatalf("during lock: %+v", st.Status)
		}

		release()
		want := "Index ready. Embeddings unavailable; using lexical and symbol index."
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			st = d.Handle(t.Context(), query.Request{Op: "status"})
			if st.Status.Message == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("after lock release: %+v", st.Status)
			}
		}
	})

	t.Run("fake_backend_and_edit_during_lock", func(t *testing.T) {
		dirs := t.TempDir()
		t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
		t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
		t.Setenv("PHONON_MODEL", "")
		if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
			t.Fatal(err)
		}
		cache, err := embed.CacheDir()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cache, "models"), 0o755); err != nil {
			t.Fatal(err)
		}
		release, err := embed.HoldLock(cache, "gemma2")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { release() })

		root := t.TempDir()
		aPath := filepath.Join(root, "a.go")
		if err := os.WriteFile(aPath, []byte("package a\nfunc A() int { return 1 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fake := &countingBackend{}
		d := embedDaemon(t, root, fake)
		if err := d.Build(t.Context()); err != nil {
			t.Fatal(err)
		}
		if st := d.Handle(t.Context(), query.Request{Op: "status"}); st.Status.FilesEmbedded != 0 {
			t.Fatalf("embedded while locked: %+v", st.Status)
		}

		release()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if st := d.Handle(t.Context(), query.Request{Op: "status"}); st.Status.FilesEmbedded == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("did not embed after lock release")
			}
		}
		_ = fake.take()

		release2, err := embed.HoldLock(cache, "gemma2")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { release2() })
		if err := os.WriteFile(aPath, []byte("package a\nfunc A() int { return 2 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		d.applyPath(aPath)
		time.Sleep(60 * time.Millisecond) // quiet timer fires while download lock is active
		release2()

		var got []string
		for deadline := time.Now().Add(5 * time.Second); len(got) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			got = fake.take()
		}
		if len(got) == 0 || !strings.Contains(got[0], "return 2") {
			t.Fatalf("edit during lock not retried after release: %q", got)
		}
	})
}

func TestEmbeddingRestartByteIdenticalAndKeepsUnreadable(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		t.Skip("noembed build")
	}
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "")
	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	aPath := filepath.Join(root, "a.go")
	bPath := filepath.Join(root, "b.go")
	if err := os.WriteFile(aPath, []byte("package a\nfunc A() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte("package a\nfunc B() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := embedDaemon(t, root, &countingBackend{})
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	vecPath := filepath.Join(root, ".phonon", "snapshot", "vectors.bin")
	raw1, err := os.ReadFile(vecPath)
	if err != nil {
		t.Fatal(err)
	}
	// Replace vectors.bin with a fixed sentinel on disk so any rewrite changes bytes.
	fake2 := &countingBackend{}
	d2 := embedDaemon(t, root, fake2)
	if err := d2.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fake2.take(); len(got) != 0 {
		t.Fatalf("restart called Embed %d times", len(got))
	}
	raw2, err := os.ReadFile(vecPath)
	if err != nil || !bytes.Equal(raw1, raw2) {
		t.Fatalf("vectors.bin changed on clean restart (err=%v len1=%d len2=%d)", err, len(raw1), len(raw2))
	}

	if err := os.Chmod(bPath, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bPath, 0o644) })
	if f, openErr := os.Open(bPath); openErr == nil {
		f.Close()
		t.Skip("filesystem does not enforce chmod 0000")
	}

	fake3 := &countingBackend{}
	d3 := embedDaemon(t, root, fake3)
	if err := d3.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fake3.take(); len(got) != 0 {
		t.Fatalf("unreadable restart called Embed %d times", len(got))
	}
	if st := d3.Handle(t.Context(), query.Request{Op: "status"}); st.Status.FilesEmbedded != 2 {
		t.Fatalf("unreadable file dropped from vectors: %+v", st.Status)
	}
	raw3, err := os.ReadFile(vecPath)
	if err != nil || !bytes.Equal(raw1, raw3) {
		t.Fatalf("vectors.bin changed when unreadable file kept (err=%v)", err)
	}
}

type badWidthBackend struct {
	embed.Backend
	dims int
}

func (b *badWidthBackend) Embed(ctx context.Context, in []string) ([][]float32, error) {
	out := make([][]float32, len(in))
	for i := range out {
		out[i] = make([]float32, b.dims)
	}
	return out, nil
}

func TestEmbeddingBadWidthAndSaveFailure(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		t.Skip("noembed build")
	}
	t.Run("bad_width", func(t *testing.T) {
		dirs := t.TempDir()
		t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
		t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
		t.Setenv("PHONON_MODEL", "")
		if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\nfunc A() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		d := mustDaemon(t, root)
		d.openBackend = func(spec embed.ModelSpec) (embed.Backend, error) {
			inner, err := embed.NewFakeBackend(spec)
			return &badWidthBackend{Backend: inner, dims: spec.DefaultDims - 1}, err
		}
		if err := d.Build(t.Context()); err != nil {
			t.Fatal(err)
		}
		st := d.Handle(t.Context(), query.Request{Op: "status"})
		want := "Index ready. Embeddings unavailable; using lexical and symbol index."
		if st.Status.Phase != "ready" || st.Status.Message != want || st.Status.FilesEmbedded != 0 || st.Status.ChunksEmbedded != 0 {
			t.Fatalf("bad width status: %+v", st.Status)
		}
	})

	t.Run("save_failure", func(t *testing.T) {
		dirs := t.TempDir()
		t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
		t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
		t.Setenv("PHONON_MODEL", "")
		if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\nfunc A() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		vecDir := filepath.Join(root, ".phonon", "snapshot", "vectors.bin")
		if err := os.MkdirAll(vecDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(vecDir, "keep"), []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		d := embedDaemon(t, root, &countingBackend{})
		if err := d.Build(t.Context()); err != nil {
			t.Fatal(err)
		}
		st := d.Handle(t.Context(), query.Request{Op: "status"})
		want := "Index ready. Embeddings unavailable; using lexical and symbol index."
		if st.Status.Phase != "ready" || st.Status.Message != want || st.Status.FilesEmbedded != 0 || st.Status.ChunksEmbedded != 0 {
			t.Fatalf("save failure status: %+v", st.Status)
		}
	})
}

func waitIdle(t *testing.T, d *Daemon) {
	t.Helper()
	d.embedRun.Lock()
	d.embedRun.Unlock()
}

func TestEmbeddingUnavailable(t *testing.T) {
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "")
	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := d.Handle(t.Context(), query.Request{Op: "status"})
	want := "Index ready. Embeddings unavailable; using lexical and symbol index."
	if !embed.EmbeddingsEnabled() {
		want = "Index ready."
	}
	if st.Status.Phase != "ready" || st.Status.Message != want {
		t.Fatalf("%+v", st.Status)
	}
}

func TestDaemonLogAndTelemetry(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(root, "secret.go")
	if err := os.WriteFile(bad, []byte("package secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(bad, 0o644) })
	unreadable := false
	if f, err := os.Open(bad); err != nil {
		unreadable = true
	} else {
		f.Close()
	}

	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}

	resp := d.Handle(t.Context(), query.Request{Op: "status"})
	if !resp.OK {
		t.Fatalf("status error: %+v", resp.Error)
	}
	if resp.Status.IndexBytes <= 0 {
		t.Fatalf("expected IndexBytes > 0, got %+v", resp.Status)
	}
	if unreadable && resp.Status.Errors == 0 {
		t.Fatalf("expected unreadable file to increment Errors, got %+v", resp.Status)
	}

	logPath := filepath.Join(root, ".phonon", "daemon.log")
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read daemon.log: %v", err)
	}
	logText := string(raw)
	for _, want := range []string{"INFO phase=walk ", "INFO phase=trigrams ", "INFO phase=symbols ", "INFO phase=save ", "bytes=", "INFO phase=ready "} {
		if !strings.Contains(logText, want) {
			t.Fatalf("daemon.log missing %q:\n%s", want, logText)
		}
	}
	if unreadable && !strings.Contains(logText, `ERROR stage=trigram_read path="secret.go"`) {
		t.Fatalf("daemon.log missing trigram_read error for secret.go:\n%s", logText)
	}
}

func TestDaemonMapUsesExactBPETokens(t *testing.T) {
	root := t.TempDir()
	// "func AlphaBetaGammaDelta(a, b, c, d, e, f int) int" is 50 bytes (byte/4 = 13),
	// whereas o200k_base encodes it in more tokens because of punctuation/separators.
	sig1 := "func Alpha(a, b, c, d, e, f, g, h int) int {"
	sig2 := "func Beta() int {"
	src := "package alpha\n" + sig1 + "\n\treturn 0\n}\n" + sig2 + "\n\treturn 1\n}\n"
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	tok := tokens.Default()
	cost1 := tok.Count(sig1)
	cost2 := tok.Count(sig2)
	byteEst := (len(sig1)+3)/4 + (len(sig2)+3)/4
	if byteEst >= cost1+cost2 {
		t.Fatalf("fixture should have BPE cost (%d) > byte/4 estimate (%d)", cost1+cost2, byteEst)
	}

	// Budget fits sig1 + sig2 under the 4-byte estimate, but only sig1 under exact BPE.
	budget := cost1 + cost2 - 1
	if budget < byteEst {
		budget = byteEst
	}
	if budget >= cost1+cost2 {
		t.Fatalf("unexpected budget %d vs %d", budget, cost1+cost2)
	}
	resp := d.Handle(t.Context(), query.Request{
		Op:     "map",
		Query:  "Alpha",
		Budget: budget,
	})
	if !resp.OK {
		t.Fatalf("map failed: %+v", resp.Error)
	}
	if len(resp.Lines) != 1 || resp.Lines[0] != sig1 {
		t.Fatalf("expected only sig1 within exact BPE budget %d (cost1=%d cost2=%d), got %q", budget, cost1, cost2, resp.Lines)
	}
}

func TestDaemonPackAndSemanticUseVectors(t *testing.T) {
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "gemma2")
	root := filepath.Join(dirs, "repo")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "package p\nfunc Alpha() {}\nfunc Beta() { _ = \"beta-token\" }\n"
	if err := os.WriteFile(filepath.Join(root, "p.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	opens := 0
	d.openBackend = func(spec embed.ModelSpec) (embed.Backend, error) {
		opens++
		return embed.NewFakeBackend(spec)
	}
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := d.Handle(t.Context(), query.Request{Op: "pack", Query: "Beta"})
	if !before.OK || before.Pack == nil || len(before.Pack.Focal) == 0 || before.Pack.Focal[0].Name != "Beta" {
		t.Fatalf("lexical pack %+v", before.Pack)
	}
	if !embed.EmbeddingsEnabled() {
		sem := d.Handle(t.Context(), query.Request{Op: "search", Query: "Beta", Semantic: true})
		if !sem.OK || len(sem.Hits) == 0 || sem.Hits[0].Name != "Beta" {
			t.Fatalf("lexical semantic %+v", sem.Hits)
		}
		return
	}

	spec, err := embed.Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	backend, err := embed.NewFakeBackend(spec)
	if err != nil {
		t.Fatal(err)
	}
	qv, err := backend.Embed(t.Context(), []string{spec.FormatQuery("Beta")})
	if err != nil {
		t.Fatal(err)
	}
	var alpha store.Symbol
	for _, sym := range d.store.View().Symbols {
		if sym.Name == "Alpha" && sym.Kind == "func" {
			alpha = sym
		}
	}
	if alpha.ID == 0 {
		t.Fatal("missing Alpha")
	}
	set := vectors.New(spec.ID, spec.DefaultDims).Swap(vectors.Update{Files: map[uint32][]vectors.Entry{
		alpha.FileID: {{
			Record: vectors.Record{
				Hash:      sha256.Sum256([]byte("alpha")),
				FileID:    alpha.FileID,
				SymbolID:  alpha.ID,
				StartLine: uint32(alpha.StartLine),
				EndLine:   uint32(alpha.EndLine),
			},
			Vec: qv[0],
		}},
	}})
	d.mu.Lock()
	d.vecs = set
	d.vecModel = spec.ID
	d.vecDims = spec.DefaultDims
	d.mu.Unlock()

	opened := opens
	after := d.Handle(t.Context(), query.Request{Op: "pack", Query: "Beta"})
	if !after.OK || after.Pack == nil || len(after.Pack.Focal) == 0 || after.Pack.Focal[0].Name != "Alpha" {
		t.Fatalf("vector pack %+v", after.Pack)
	}
	sem := d.Handle(t.Context(), query.Request{Op: "search", Query: "Beta", Semantic: true})
	if !sem.OK || len(sem.Hits) == 0 || sem.Hits[0].Name != "Alpha" || sem.Hits[0].Kind != "func" {
		t.Fatalf("semantic %+v", sem.Hits)
	}
	plain := d.Handle(t.Context(), query.Request{Op: "search", Query: "Beta"})
	if !plain.OK || len(plain.Hits) == 0 || plain.Hits[0].Name != "" || plain.Hits[0].Mid != "Beta" {
		t.Fatalf("trigram %+v", plain.Hits)
	}
	if opens-opened > 1 {
		t.Fatalf("backend opened %d times across pack and semantic search", opens-opened)
	}
}

func TestSemanticGlobPhraseAndTruncation(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc AuthGo() {}\nfunc VerifyToken() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.py"), []byte("def AuthGo():\n    pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	open := d.Handle(t.Context(), query.Request{Op: "search", Query: "AuthGo", Semantic: true})
	sawPy := false
	for _, hit := range open.Hits {
		if hit.Path == "b.py" {
			sawPy = true
		}
	}
	if !open.OK || !sawPy {
		t.Fatalf("fixture %+v", open.Hits)
	}
	globbed := d.Handle(t.Context(), query.Request{Op: "search", Query: "AuthGo", Semantic: true, Glob: "*.go"})
	if !globbed.OK || len(globbed.Hits) == 0 {
		t.Fatalf("glob %+v", globbed.Hits)
	}
	for _, hit := range globbed.Hits {
		if hit.Path != "a.go" {
			t.Fatalf("glob leaked %+v", globbed.Hits)
		}
	}
	short := d.Handle(t.Context(), query.Request{Op: "search", Query: "x", Semantic: true})
	if !short.OK || !short.Scanned || !short.Semantic {
		t.Fatalf("scanned %+v", short)
	}
	cut := d.Handle(t.Context(), query.Request{Op: "search", Query: "AuthGo", Semantic: true, Limit: 1})
	if !cut.OK || !cut.Truncated || len(cut.Hits) != 1 {
		t.Fatalf("truncated %+v hits %d", cut.Truncated, len(cut.Hits))
	}
	phrase := d.Handle(t.Context(), query.Request{Op: "search", Query: "verify token", Semantic: true})
	if !phrase.OK || len(phrase.Hits) == 0 || phrase.Hits[0].Name != "VerifyToken" {
		t.Fatalf("phrase %+v", phrase.Hits)
	}
}

func TestSemanticCaseAndWordSkipLooseFuzzy(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() {}\nfunc AlphaBeta() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	plain := d.Handle(t.Context(), query.Request{Op: "search", Query: "alpha", Semantic: true})
	if !hasName(plain.Hits, "Alpha") || !hasName(plain.Hits, "AlphaBeta") {
		t.Fatalf("plain %+v", plain.Hits)
	}
	cased := d.Handle(t.Context(), query.Request{Op: "search", Query: "alpha", Semantic: true, Case: true})
	if hasName(cased.Hits, "Alpha") || hasName(cased.Hits, "AlphaBeta") {
		t.Fatalf("case %+v", cased.Hits)
	}
	word := d.Handle(t.Context(), query.Request{Op: "search", Query: "Alpha", Semantic: true, Word: true})
	if !hasName(word.Hits, "Alpha") || hasName(word.Hits, "AlphaBeta") {
		t.Fatalf("word %+v", word.Hits)
	}
}

func hasName(hits []query.Hit, name string) bool {
	for _, hit := range hits {
		if hit.Name == name {
			return true
		}
	}
	return false
}

type closingBackend struct {
	embed.Backend
	closes *atomic.Int32
}

func (b closingBackend) Close() error {
	b.closes.Add(1)
	return b.Backend.Close()
}

func TestBackendClosesWhenModelIsNone(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		return
	}
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "gemma2")
	root := filepath.Join(dirs, "repo")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	var closes atomic.Int32
	d.openBackend = func(spec embed.ModelSpec) (embed.Backend, error) {
		b, err := embed.NewFakeBackend(spec)
		if err != nil {
			return nil, err
		}
		return closingBackend{Backend: b, closes: &closes}, nil
	}
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.backendMu.Lock()
	resident := d.backend != nil
	d.backendMu.Unlock()
	if !resident || closes.Load() != 0 {
		t.Fatalf("cached backend nil=%v closes=%d", !resident, closes.Load())
	}
	if err := embed.SaveConfig(embed.Config{Model: "none", Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PHONON_MODEL", "")
	resp := d.Handle(t.Context(), query.Request{Op: "pack", Query: "Alpha"})
	if !resp.OK {
		t.Fatalf("pack %+v", resp.Error)
	}
	d.backendMu.Lock()
	resident = d.backend != nil
	d.backendMu.Unlock()
	if closes.Load() != 1 || resident {
		t.Fatalf("closes=%d backend nil=%v", closes.Load(), !resident)
	}
}

func TestExportTokensDoesNotOpenBackend(t *testing.T) {
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "gemma2")
	root := filepath.Join(dirs, "repo")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	opens := 0
	d.openBackend = func(spec embed.ModelSpec) (embed.Backend, error) {
		opens++
		return embed.NewFakeBackend(spec)
	}
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.closeBackend()
	opens = 0
	if embed.EmbeddingsEnabled() {
		spec, err := embed.Lookup("gemma2")
		if err != nil {
			t.Fatal(err)
		}
		var alpha store.Symbol
		for _, sym := range d.store.View().Symbols {
			if sym.Name == "Alpha" && sym.Kind == "func" {
				alpha = sym
			}
		}
		if alpha.ID == 0 {
			t.Fatal("missing Alpha")
		}
		d.mu.Lock()
		d.vecs = vectors.New(spec.ID, spec.DefaultDims).Swap(vectors.Update{Files: map[uint32][]vectors.Entry{
			alpha.FileID: {{
				Record: vectors.Record{Hash: sha256.Sum256([]byte("alpha")), FileID: alpha.FileID, SymbolID: alpha.ID},
				Vec:    make([]float32, spec.DefaultDims),
			}},
		}})
		d.vecModel = spec.ID
		d.vecDims = spec.DefaultDims
		d.mu.Unlock()
	}
	resp := d.Handle(t.Context(), query.Request{Op: "tokens", Query: "Alpha"})
	if !resp.OK {
		t.Fatalf("tokens %+v", resp.Error)
	}
	if opens != 0 {
		t.Fatalf("tokens opened the backend %d times", opens)
	}
}

func TestDaemonRejectsRelativeTokenizerPath(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"map", "pack", "tokens"} {
		resp := d.Handle(t.Context(), query.Request{
			Op:        op,
			Query:     "Hello",
			Tokenizer: "./tokenizer.json",
		})
		if resp.OK || resp.Error == nil || resp.Error.Code != "invalid_query" {
			t.Fatalf("%s with relative tokenizer: expected invalid_query, got %+v", op, resp)
		}
	}
}

func TestExportTokensVecInlineAndSpillover(t *testing.T) {
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "none")

	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() int { return 1 }\nfunc Beta() int { return Alpha() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Model none or -tags noembed returns empty partial success instead of an error.
	empty := d.Handle(t.Context(), query.Request{Op: "tokens", Query: "Alpha", Format: "vec"})
	if !empty.OK || !empty.Partial || empty.Tokens == nil {
		t.Fatalf("expected empty partial success, got %+v", empty)
	}
	if empty.Tokens.Format != "vec" || len(empty.Tokens.Shape) != 2 || empty.Tokens.Shape[0] != 0 || empty.Tokens.Shape[1] != 0 || len(empty.Tokens.Spans) != 0 {
		t.Fatalf("unexpected empty vec tokens: %+v", empty.Tokens)
	}
	badFmt := d.Handle(t.Context(), query.Request{Op: "tokens", Query: "Alpha", Format: "bogus"})
	if badFmt.OK || badFmt.Error == nil || badFmt.Error.Code != "invalid_query" {
		t.Fatalf("expected invalid_query for bogus format, got %+v", badFmt)
	}
	badDType := d.Handle(t.Context(), query.Request{Op: "tokens", Query: "Alpha", Format: "vec", DType: "bf16"})
	if badDType.OK || badDType.Error == nil || badDType.Error.Code != "invalid_query" {
		t.Fatalf("expected invalid_query for bogus dtype, got %+v", badDType)
	}

	// Symlink safety: .phonon/tmp symlinked outside root must be rejected and untouched on cleanup.
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "vec-keep.bin")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmpLink := filepath.Join(root, ".phonon", "tmp")
	if err := os.Symlink(outside, tmpLink); err != nil {
		t.Fatal(err)
	}
	if _, err := d.writeVecTmp([]byte("bad")); err == nil {
		t.Fatal("writeVecTmp followed symlinked .phonon/tmp")
	}
	d.cleanupTmp(true)
	if got, err := os.ReadFile(outsideFile); err != nil || string(got) != "keep" {
		t.Fatalf("cleanupTmp touched outside file: got=%q err=%v", got, err)
	}
	_ = os.Remove(tmpLink)

	if !embed.EmbeddingsEnabled() {
		return
	}

	t.Setenv("PHONON_MODEL", "gemma2")
	spec, err := embed.Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	d2 := mustDaemon(t, root)
	d2.openBackend = embed.NewFakeBackend
	if err := d2.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer d2.closeBackend()

	// Inline fp16 and int8 from FakeBackend-built vectors.
	fp16 := d2.Handle(t.Context(), query.Request{Op: "tokens", Query: "Alpha", Format: "vec"})
	if !fp16.OK || fp16.Partial || fp16.Tokens == nil {
		t.Fatalf("inline fp16 = %+v", fp16)
	}
	n := fp16.Tokens.Shape[0]
	dims := fp16.Tokens.Shape[1]
	if n == 0 || dims != uint32(spec.DefaultDims) || len(fp16.Tokens.Tensor) != int(n*dims*2) || fp16.Tokens.TensorPath != "" {
		t.Fatalf("unexpected inline fp16 tokens: shape=%v tensor=%d path=%q", fp16.Tokens.Shape, len(fp16.Tokens.Tensor), fp16.Tokens.TensorPath)
	}

	int8Resp := d2.Handle(t.Context(), query.Request{Op: "tokens", Query: "Alpha", Format: "vec", DType: "int8"})
	if !int8Resp.OK || int8Resp.Tokens == nil || int8Resp.Tokens.DType != "int8" {
		t.Fatalf("inline int8 = %+v", int8Resp)
	}
	if len(int8Resp.Tokens.Tensor) != int(n*dims) || len(int8Resp.Tokens.Scales) != int(n) {
		t.Fatalf("int8 len=%d scales=%d want %d/%d", len(int8Resp.Tokens.Tensor), len(int8Resp.Tokens.Scales), n*dims, n)
	}

	// Forced spillover: verify 0600 permissions and zero-copy unix.Mmap contents.
	d2.vecInlineMax = 1
	spilled := d2.Handle(t.Context(), query.Request{Op: "tokens", Query: "Alpha", Format: "vec"})
	if !spilled.OK || spilled.Tokens == nil || spilled.Tokens.Tensor != nil || spilled.Tokens.TensorPath == "" {
		t.Fatalf("forced spillover = %+v", spilled)
	}
	if !strings.HasPrefix(spilled.Tokens.TensorPath, filepath.Join(root, ".phonon", "tmp")+string(filepath.Separator)) {
		t.Fatalf("unexpected tensorPath %q", spilled.Tokens.TensorPath)
	}
	info, err := os.Stat(spilled.Tokens.TensorPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("tmp tensor stat=%v err=%v", info, err)
	}
	f, err := os.Open(spilled.Tokens.TensorPath)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := unix.Mmap(int(f.Fd()), 0, int(info.Size()), unix.PROT_READ, unix.MAP_SHARED)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mapped, fp16.Tokens.Tensor) {
		_ = unix.Munmap(mapped)
		t.Fatal("mmap tensor bytes differ from inline fp16 bytes")
	}
	_ = unix.Munmap(mapped)

	// Real > 4 MiB spillover over Unix socket with default vecInlineMax (0).
	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 768, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	sockRoot := shortRoot(t)
	if err := os.WriteFile(filepath.Join(sockRoot, "a.go"), []byte("package p\nfunc Alpha() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := New(sockRoot)
	if err != nil {
		t.Fatal(err)
	}
	srv.openBackend = embed.NewFakeBackend
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ctx) }()
	waitDaemonSocket(t, sockRoot, errc)
	waitEmbedReady(t, sockRoot)

	var fid uint32
	for _, rec := range srv.store.View().Files {
		if rec.Path == "a.go" {
			fid = rec.ID
		}
	}
	if fid == 0 {
		t.Fatal("missing a.go file ID")
	}
	const bigN = 2048
	const bigD = 768
	unit768 := make([]float32, bigD)
	unit768[0] = 1
	entries := make([]vectors.Entry, bigN)
	for i := range entries {
		var buf [8]byte
		buf[0], buf[1] = byte(i), byte(i>>8)
		entries[i] = vectors.Entry{
			Record: vectors.Record{
				Hash:      sha256.Sum256(buf[:]),
				FileID:    fid,
				SymbolID:  0,
				StartLine: 1,
				EndLine:   2,
			},
			Vec: unit768,
		}
	}
	bigSet := vectors.New("gemma2", bigD).Swap(vectors.Update{Files: map[uint32][]vectors.Entry{fid: entries}})
	srv.embedRun.Lock()
	srv.mu.Lock()
	srv.vecs = bigSet
	srv.vecModel = "gemma2"
	srv.vecDims = bigD
	srv.mu.Unlock()
	srv.embedRun.Unlock()

	sockResp, err := query.Call(sockRoot, query.Request{Op: "tokens", Query: "Alpha", Format: "vec", Budget: bigN})
	if err != nil {
		t.Fatalf("socket Call: %v", err)
	}
	if !sockResp.OK || sockResp.Tokens == nil || sockResp.Tokens.Tensor != nil || sockResp.Tokens.TensorPath == "" {
		t.Fatalf("expected >4 MiB socket spillover, got %+v", sockResp)
	}
	st, err := os.Stat(sockResp.Tokens.TensorPath)
	if err != nil || st.Size() != bigN*bigD*2 {
		t.Fatalf("spilled size=%v err=%v want %d", st, err, bigN*bigD*2)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestExportTokensVecTmpTTLAndShutdownCleanup(t *testing.T) {
	// Case 1: TTL sweep deletes expired tensor files while daemon stays running.
	rootTTL := shortRoot(t)
	if err := os.WriteFile(filepath.Join(rootTTL, "a.go"), []byte("package p\nfunc Alpha() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d1, err := New(rootTTL)
	if err != nil {
		t.Fatal(err)
	}
	d1.vecTmpTTL = 30 * time.Millisecond
	ctx1, cancel1 := context.WithCancel(t.Context())
	defer cancel1()
	err1 := make(chan error, 1)
	go func() { err1 <- d1.Serve(ctx1) }()
	waitDaemonSocket(t, rootTTL, err1)

	p1, err := d1.writeVecTmp([]byte("ttl-payload"))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(p1); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("TTL sweep did not remove %s", p1)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel1()
	if err := <-err1; err != nil {
		t.Fatal(err)
	}

	// Case 2: Shutdown wipes remaining tensor files even with a long TTL.
	rootShut := shortRoot(t)
	if err := os.WriteFile(filepath.Join(rootShut, "a.go"), []byte("package p\nfunc Alpha() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d2, err := New(rootShut)
	if err != nil {
		t.Fatal(err)
	}
	d2.vecTmpTTL = 5 * time.Minute
	ctx2, cancel2 := context.WithCancel(t.Context())
	err2 := make(chan error, 1)
	go func() { err2 <- d2.Serve(ctx2) }()
	waitDaemonSocket(t, rootShut, err2)

	p2, err := d2.writeVecTmp([]byte("shutdown-payload"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("expected tmp tensor before shutdown: %v", err)
	}
	cancel2()
	if err := <-err2; err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(rootShut, ".phonon", "tmp"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "vec-") {
			t.Fatalf("shutdown left %s behind", e.Name())
		}
	}
}

func TestExportTokensVecMaxBudgetFrameTrim(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		return
	}
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "gemma2")
	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 8, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}

	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	srv.openBackend = embed.NewFakeBackend
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ctx) }()
	waitDaemonSocket(t, root, errc)
	waitEmbedReady(t, root)

	var fid uint32
	for _, rec := range srv.store.View().Files {
		if rec.Path == "a.go" {
			fid = rec.ID
		}
	}
	if fid == 0 {
		t.Fatal("missing a.go")
	}

	const maxN = 32768
	const dims = 8
	unit := make([]float32, dims)
	unit[0] = 1
	entries := make([]vectors.Entry, maxN)
	for i := range entries {
		var buf [4]byte
		buf[0], buf[1], buf[2] = byte(i), byte(i>>8), byte(i>>16)
		entries[i] = vectors.Entry{
			Record: vectors.Record{
				Hash:      sha256.Sum256(buf[:]),
				FileID:    fid,
				SymbolID:  0,
				StartLine: 1,
				EndLine:   2,
			},
			Vec: unit,
		}
	}
	bigSet := vectors.New("gemma2", dims).Swap(vectors.Update{Files: map[uint32][]vectors.Entry{fid: entries}})
	srv.embedRun.Lock()
	srv.mu.Lock()
	srv.vecs = bigSet
	srv.vecModel = "gemma2"
	srv.vecDims = dims
	srv.mu.Unlock()
	srv.embedRun.Unlock()

	for _, tc := range []struct {
		dtype     string
		elemBytes int64
	}{
		{"fp16", 2},
		{"int8", 1},
	} {
		resp, err := query.Call(root, query.Request{Op: "tokens", Query: "Alpha", Format: "vec", DType: tc.dtype, Budget: maxN})
		if err != nil {
			t.Fatalf("%s Call: %v", tc.dtype, err)
		}
		if !resp.OK || !resp.Partial || resp.Tokens == nil {
			t.Fatalf("%s unexpected resp: %+v", tc.dtype, resp)
		}
		tok := resp.Tokens
		if tok.Tensor != nil || tok.TensorPath == "" {
			t.Fatalf("%s expected spilled tensorPath, got tensor=%d path=%q", tc.dtype, len(tok.Tensor), tok.TensorPath)
		}
		n := int(tok.Shape[0])
		if n <= 0 || n >= maxN || len(tok.Spans) != n || tok.TokensUsed != n {
			t.Fatalf("%s trimmed n=%d spans=%d used=%d", tc.dtype, n, len(tok.Spans), tok.TokensUsed)
		}
		if tc.dtype == "int8" && len(tok.Scales) != n {
			t.Fatalf("int8 scales=%d want %d", len(tok.Scales), n)
		}
		st, err := os.Stat(tok.TensorPath)
		if err != nil || st.Size() != int64(n)*dims*tc.elemBytes {
			t.Fatalf("%s file stat=%v err=%v want=%d", tc.dtype, st, err, int64(n)*dims*tc.elemBytes)
		}
		body, err := json.Marshal(resp)
		if err != nil || len(body) > query.MaxFrame {
			t.Fatalf("%s marshaled len=%d > MaxFrame=%d err=%v", tc.dtype, len(body), query.MaxFrame, err)
		}
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestExportTokensVecUsesResidentSetWhenEmbedUnavailable(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		return
	}
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "gemma2")

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	d.openBackend = embed.NewFakeBackend
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer d.closeBackend()

	d.mu.Lock()
	d.embedUnavailable = true
	d.mu.Unlock()

	resp := d.Handle(t.Context(), query.Request{Op: "tokens", Query: "Alpha", Format: "vec"})
	if !resp.OK || !resp.Partial || resp.Tokens == nil {
		t.Fatalf("expected partial ok with resident vectors, got %+v", resp)
	}
	if resp.Tokens.Shape[0] == 0 || len(resp.Tokens.Tensor) == 0 {
		t.Fatalf("expected non-empty resident vectors, got %+v", resp.Tokens)
	}
}

func TestWriteVecTmpRejectsMidFlightStateDirSymlinkSwap(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	outsideKeep := filepath.Join(outside, "vec-keep.bin")
	if err := os.WriteFile(outsideKeep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := mustDaemon(t, root)
	if _, err := ensureStateDir(root); err != nil {
		t.Fatal(err)
	}

	// Swap .phonon for a symlink to outside between opening .phonon and opening tmp.
	d.afterStateDirOpen = func() {
		stateDir := filepath.Join(root, ".phonon")
		_ = os.Rename(stateDir, filepath.Join(root, ".phonon.orig"))
		_ = os.Symlink(outside, stateDir)
	}
	path, err := d.writeVecTmp([]byte("payload"))
	if err != nil {
		t.Fatalf("writeVecTmp with pinned state fd err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "tmp")); !os.IsNotExist(err) {
		t.Fatalf("writeVecTmp created tmp in outside dir: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".phonon.orig", "tmp", filepath.Base(path))); err != nil {
		t.Fatalf("expected tensor in original state dir, err=%v", err)
	}
	d.afterStateDirOpen = nil

	// Subsequent writeVecTmp and cleanupTmp from root fd reject the symlinked .phonon and leave outside untouched.
	if _, err := d.writeVecTmp([]byte("reject")); err == nil {
		t.Fatal("writeVecTmp followed symlinked .phonon")
	}
	d.cleanupTmp(true)
	if got, err := os.ReadFile(outsideKeep); err != nil || string(got) != "keep" {
		t.Fatalf("cleanupTmp modified outside file: got=%q err=%v", got, err)
	}
}

func TestNeedsTensorSpillExactFrameBoundary(t *testing.T) {
	d := mustDaemon(t, t.TempDir())
	// Base64 size is within 64 KiB of MaxFrame (4,173,336 bytes), but total marshaled JSON <= MaxFrame.
	raw := make([]byte, 3_130_000)
	resp := query.Response{
		OK: true,
		Tokens: &query.TokensResult{
			Format: "vec",
			DType:  "fp16",
			Shape:  []uint32{1, 1},
			Tensor: raw,
			Spans:  []query.TokenSpan{},
		},
	}
	body, err := json.Marshal(resp)
	if err != nil || len(body) > query.MaxFrame {
		t.Fatalf("fixture should fit MaxFrame: len=%d err=%v", len(body), err)
	}
	if d.needsTensorSpill(resp) {
		t.Fatalf("needsTensorSpill returned true for %d-byte JSON <= MaxFrame (%d)", len(body), query.MaxFrame)
	}
}

func TestShutdownWaitsForInFlightWriteVecTmpBeforeCleanup(t *testing.T) {
	if !embed.EmbeddingsEnabled() {
		return
	}
	dirs := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(dirs, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(dirs, "cache"))
	t.Setenv("PHONON_MODEL", "gemma2")

	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	srv.openBackend = embed.NewFakeBackend
	srv.vecInlineMax = 1

	entered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	srv.beforeTmpRename = func() {
		hookOnce.Do(func() {
			close(entered)
			<-release
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ctx) }()
	waitDaemonSocket(t, root, errc)
	waitEmbedReady(t, root)

	callDone := make(chan struct{})
	go func() {
		defer close(callDone)
		_, _ = query.Call(root, query.Request{Op: "tokens", Query: "Alpha", Format: "vec"})
	}()

	<-entered
	cancel()
	// Give Serve goroutine a moment to hit bg.Wait() before letting rename complete.
	time.Sleep(20 * time.Millisecond)
	close(release)

	<-callDone
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".phonon", "tmp"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "vec-") {
			t.Fatalf("shutdown left %s behind after in-flight writeVecTmp", e.Name())
		}
	}
}

func waitDaemonSocket(t *testing.T, root string, errc <-chan error) {
	t.Helper()
	sock := filepath.Join(root, ".phonon", "daemon.sock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		select {
		case err := <-errc:
			t.Fatalf("daemon exited early: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("socket did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitEmbedReady(t *testing.T, root string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		resp, err := query.Call(root, query.Request{Op: "status"})
		if err == nil && resp.OK && resp.Status.Phase == "ready" && resp.Status.ChunksEmbedded > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon embed did not finish: resp=%+v err=%v", resp, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
