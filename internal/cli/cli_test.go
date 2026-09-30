package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"context-engine/internal/daemon"
)

func TestUnknownFlag(t *testing.T) {
	var out bytes.Buffer
	code := Run([]string{"find", "a", "--nope"}, &out)
	if code != 2 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "error: unknown_flag") || !strings.Contains(out.String(), "ok: false") {
		t.Fatalf("%s", out.String())
	}
}

func TestFindTOONAndJSON(t *testing.T) {
	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go daemon.Serve(ctx, root)
	waitSocket(t, root)

	var out bytes.Buffer
	code := Run([]string{"find", "alpha", "--root", root}, &out)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	text := out.String()
	for _, want := range []string{"phase: indexing", "message: Text index 0/1. Search is partial.", "partial: false", "hits[1]{path,kind,line}:", "  alpha.go,path,0"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in\n%s", want, text)
		}
	}

	out.Reset()
	code = Run([]string{"find", "alpha", "--root", root, "--json"}, &out)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), `"ok":true`) || !strings.Contains(out.String(), `"path":"alpha.go"`) {
		t.Fatalf("%s", out.String())
	}

	out.Reset()
	code = Run([]string{"--root", root}, &out)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "phase: indexing") || !strings.Contains(out.String(), "description: Index one worktree") {
		t.Fatalf("%s", out.String())
	}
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

func waitSocket(t *testing.T, root string) {
	t.Helper()
	sock := filepath.Join(root, ".context-engine", "daemon.sock")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("socket did not appear")
}
