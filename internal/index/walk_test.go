package index

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

func TestWalkIgnoreSymlinkOversizedAndBinary(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "*.log\nsecret/\n!secret/keep.txt\n")
	write("sub/.gitignore", "!keep.log\n")
	write("top.log", "nope")
	write("keep.log", "nope")
	write("sub/keep.log", "yes")
	write("sub/other.log", "nope")
	write("sub/note.txt", "yes")
	write("secret/keep.txt", "hidden")
	write("secret/other.txt", "hidden")
	write("visible.txt", "yes")
	write(".context-engine/daemon.sock", "nope")
	write(".git/config", "nope")
	write(".hg/store", "nope")
	write(".svn/entries", "nope")

	target := filepath.Join(root, "visible.txt")
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(root, "linked-dir")
	if err := os.Symlink(filepath.Join(root, "sub"), dirLink); err != nil {
		t.Fatal(err)
	}

	big := filepath.Join(root, "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(8<<20 + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()

	write("binary.dat", "hello\x00world")
	write("small.txt", "hello\n")

	files, errors, err := Walk(root)
	if err != nil {
		t.Fatal(err)
	}
	if errors != 0 {
		t.Fatalf("errors = %d", errors)
	}
	got := map[string]File{}
	for _, file := range files {
		if filepath.Separator == '\\' && containsBackslash(file.Path) {
			t.Fatalf("path %q uses a backslash", file.Path)
		}
		got[file.Path] = file
	}

	want := []string{
		".gitignore",
		"binary.dat",
		"big.bin",
		"small.txt",
		"sub/.gitignore",
		"sub/keep.log",
		"sub/note.txt",
		"visible.txt",
	}
	if len(got) != len(want) {
		var paths []string
		for path := range got {
			paths = append(paths, path)
		}
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	for _, path := range want {
		if _, ok := got[path]; !ok {
			t.Fatalf("missing %s", path)
		}
	}
	for _, path := range []string{
		"top.log",
		"keep.log",
		"sub/other.log",
		"secret/keep.txt",
		"secret/other.txt",
		"link.txt",
		"linked-dir",
		".context-engine/daemon.sock",
		".git/config",
		".hg/store",
		".svn/entries",
	} {
		if _, ok := got[path]; ok {
			t.Fatalf("listed excluded path %s", path)
		}
	}

	small := got["small.txt"]
	sum := sha256.Sum256([]byte("hello\n"))
	if string(small.Hash) != string(sum[:]) {
		t.Fatalf("small.txt hash = %x", small.Hash)
	}
	if got["big.bin"].Hash != nil {
		t.Fatal("oversized file was hashed")
	}
	if got["binary.dat"].Hash != nil {
		t.Fatal("file with a NUL was hashed")
	}
	if got["big.bin"].Size != 8<<20+1 {
		t.Fatalf("big.bin size = %d", got["big.bin"].Size)
	}
}

func TestWalkUnreadableDirectoryIncrementsErrors(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "blocked")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "hidden.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ok.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(blocked, 0o755) })

	files, errors, err := Walk(root)
	if err != nil {
		t.Fatal(err)
	}
	if errors < 1 {
		probe, readErr := os.ReadDir(blocked)
		if readErr == nil {
			t.Skipf("directory mode 0 is still readable, entries %d", len(probe))
		}
		t.Fatalf("errors = %d, want at least 1", errors)
	}
	for _, file := range files {
		if file.Path == "blocked/hidden.txt" {
			t.Fatal("walk descended into an unreadable directory")
		}
	}
}

func TestLookupDoesNotFollowIntermediateSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("hidden"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	file, listed, err := Lookup(root, "escape/secret.txt")
	if err != nil {
		t.Fatal(err)
	}
	if listed {
		t.Fatalf("followed symlink out of root: %+v", file)
	}
}

func TestScanReusingSkipsUnchangedSize(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep.txt")
	if err := os.WriteFile(keep, []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "edit.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keep, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(keep, 0o644) })
	if f, err := os.Open(keep); err == nil {
		f.Close()
		t.Skip("mode 0 file is still readable")
	}
	files, _, errors, err := ScanReusing(root, func(rel string, size int64) ([]byte, bool) {
		if rel == "keep.txt" && size == 4 {
			return []byte("cached"), true
		}
		return nil, false
	})
	if err != nil {
		t.Fatal(err)
	}
	if errors != 0 {
		t.Fatalf("errors = %d", errors)
	}
	got := map[string]File{}
	for _, file := range files {
		got[file.Path] = file
	}
	if string(got["keep.txt"].Hash) != "cached" {
		t.Fatalf("keep hash %q", got["keep.txt"].Hash)
	}
	sum := sha256.Sum256([]byte("old"))
	if len(got["edit.txt"].Hash) == 0 || string(got["edit.txt"].Hash) == "cached" {
		t.Fatal("changed-size file was not read")
	}
	if !bytesEqual(got["edit.txt"].Hash, sum[:]) {
		t.Fatalf("edit hash = %x", got["edit.txt"].Hash)
	}
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsBackslash(path string) bool {
	for _, r := range path {
		if r == '\\' {
			return true
		}
	}
	return false
}
