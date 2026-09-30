package daemon

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"context-engine/internal/query"
	"context-engine/internal/store"
)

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
	if resp.Status.Phase != "indexing" {
		t.Fatalf("phase %s", resp.Status.Phase)
	}
	if resp.Status.Message != "Text index 0/1. Search is partial." {
		t.Fatalf("message %q", resp.Status.Message)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].Path != "alpha.go" || resp.Hits[0].Kind != "path" {
		t.Fatalf("%+v", resp.Hits)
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
	sock := filepath.Join(root, ".context-engine", "daemon.sock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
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

func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ce")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func mustDaemon(t *testing.T, root string) *Daemon {
	t.Helper()
	d, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
