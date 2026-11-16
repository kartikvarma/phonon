package query

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureDoesNotFollowStateDirSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	const body = "999\n"
	if err := os.WriteFile(filepath.Join(outside, "daemon.pid"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".context-engine")); err != nil {
		t.Fatal(err)
	}
	_, err := Call(root, Request{Op: "status"})
	if err == nil {
		t.Fatal("expected the test binary to refuse spawning a daemon")
	}
	got, err := os.ReadFile(filepath.Join(outside, "daemon.pid"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatalf("pid outside the root changed to %q", got)
	}
}
