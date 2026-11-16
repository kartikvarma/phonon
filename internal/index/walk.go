// Package index walks one worktree into a file list.
package index

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"context-engine/internal/ignore"
)

const (
	maxHashBytes   = 8 << 20
	binaryProbeLen = 8192
)

// File is one regular file under the walk root.
// Hash is nil when the file is larger than 8 MiB or its first 8192 bytes contain a NUL.
type File struct {
	Path  string
	Size  int64
	Mtime int64
	Hash  []byte
}

// Walk lists regular files under root. Paths are slash-separated and relative
// to root. Symlinks are not followed. Directories named .git, .hg, .svn, and
// .context-engine are skipped. errors counts directories and files that could
// not be read. The walk does not invoke git.
func Walk(root string) ([]File, int, error) {
	files, _, errors, err := scan(root, nil, false)
	return files, errors, err
}

// Scan lists files and the directories the walk descended into.
// Directory paths are absolute, so a watcher can subscribe to them.
func Scan(root string) ([]File, []string, int, error) {
	return scan(root, nil, false)
}

// ScanMeta lists files and directories using directory metadata only,
// without opening files or computing content hashes.
func ScanMeta(root string) ([]File, []string, int, error) {
	return scan(root, nil, true)
}

// ScanReusing lists files. reuse is consulted before a file is opened.
// A true result supplies the hash and the file is not read.
func ScanReusing(root string, reuse func(rel string, size int64) ([]byte, bool)) ([]File, []string, int, error) {
	return scan(root, reuse, false)
}

func scan(root string, reuse func(rel string, size int64) ([]byte, bool), metaOnly bool) ([]File, []string, int, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, nil, 0, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, nil, 0, err
	}
	if !info.IsDir() {
		return nil, nil, 0, fmt.Errorf("root is not a directory")
	}

	rules := map[string]*ignore.Set{}
	var rulesFor func(dir string) *ignore.Set
	rulesFor = func(dir string) *ignore.Set {
		if set, ok := rules[dir]; ok {
			return set
		}
		parent := ignore.Empty()
		if dir != "" {
			up := path.Dir(dir)
			if up == "." {
				up = ""
			}
			parent = rulesFor(up)
		}
		set := parent
		body, readErr := os.ReadFile(filepath.Join(abs, filepath.FromSlash(dir), ".gitignore"))
		if readErr == nil {
			set = parent.WithFile(dir, string(body))
		}
		rules[dir] = set
		return set
	}

	var files []File
	var dirs []string
	errors := 0
	err = filepath.WalkDir(abs, func(full string, d fs.DirEntry, walkErr error) error {
		rel, relErr := filepath.Rel(abs, full)
		if relErr != nil {
			errors++
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			rel = ""
		}
		if hasDotDot(rel) {
			return fs.SkipDir
		}
		if walkErr != nil {
			errors++
			if d == nil || d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if rel == "" {
			dirs = append(dirs, full)
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".hg", ".svn", ".context-engine":
				return fs.SkipDir
			}
			parent := path.Dir(rel)
			if parent == "." {
				parent = ""
			}
			if rulesFor(parent).Match(rel, true) {
				return fs.SkipDir
			}
			dirs = append(dirs, full)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		dir := path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		if rulesFor(dir).Match(rel, false) {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			errors++
			files = append(files, File{Path: rel})
			return nil
		}
		file := File{Path: rel, Size: info.Size(), Mtime: info.ModTime().UnixNano()}
		if metaOnly {
			files = append(files, file)
			return nil
		}
		if reuse != nil {
			if hash, ok := reuse(rel, info.Size()); ok {
				if hash != nil {
					file.Hash = append([]byte(nil), hash...)
				}
				files = append(files, file)
				return nil
			}
		}
		hash, hashErr := contentHash(full, info.Size())
		if hashErr != nil {
			errors++
		} else {
			file.Hash = hash
		}
		files = append(files, file)
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, dirs, errors, err
}

// Lookup reports one relative file. listed is false when the path is missing,
// ignored, a directory, or a symlink. A path that leaves root is refused.
func Lookup(root, rel string) (File, bool, error) {
	if rel == "" || hasDotDot(rel) {
		return File{}, false, nil
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return File{}, false, err
	}
	full, ok := pathInside(abs, rel)
	if !ok {
		return File{}, false, nil
	}
	info, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return File{}, false, nil
		}
		return File{}, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return File{}, false, nil
	}
	for _, part := range strings.Split(rel, "/") {
		if part == ".git" || part == ".hg" || part == ".svn" || part == ".context-engine" {
			return File{}, false, nil
		}
	}
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	if rulesAt(abs, dir).Match(rel, false) {
		return File{}, false, nil
	}
	file := File{Path: rel, Size: info.Size(), Mtime: info.ModTime().UnixNano()}
	hash, err := contentHash(full, info.Size())
	if err != nil {
		return file, true, err
	}
	file.Hash = hash
	return file, true, nil
}

// ReadAndHash reads a regular file once, probes the first 8192 bytes for NUL,
// and computes its SHA-256 hash when under 8 MiB and non-binary.
func ReadAndHash(root, rel string) (body []byte, size int64, mtime int64, hash []byte, err error) {
	if rel == "" || hasDotDot(rel) {
		return nil, 0, 0, nil, fmt.Errorf("path leaves the root")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, 0, 0, nil, err
	}
	full, ok := pathInside(abs, rel)
	if !ok {
		return nil, 0, 0, nil, fmt.Errorf("path leaves the root")
	}
	f, err := os.OpenFile(full, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, 0, 0, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, 0, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, 0, nil, fmt.Errorf("file is not searchable")
	}
	size = info.Size()
	mtime = info.ModTime().UnixNano()
	if size > maxHashBytes {
		return nil, size, mtime, nil, nil
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, size, mtime, nil, err
	}
	take := min(len(buf), binaryProbeLen)
	if bytes.IndexByte(buf[:take], 0) >= 0 {
		return nil, size, mtime, nil, nil
	}
	sum := sha256.Sum256(buf)
	return buf, size, mtime, sum[:], nil
}

// ReadInto reads a regular file Lookup would list into buf, growing it if needed.
// A symlink component is refused.
func ReadInto(root, rel string, buf []byte) ([]byte, error) {
	if rel == "" || hasDotDot(rel) {
		return nil, fmt.Errorf("path leaves the root")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	full, ok := pathInside(abs, rel)
	if !ok {
		return nil, fmt.Errorf("path leaves the root")
	}
	f, err := os.OpenFile(full, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxHashBytes {
		return nil, fmt.Errorf("file is not searchable")
	}
	n := int(info.Size())
	if cap(buf) < n {
		buf = make([]byte, n)
	} else {
		buf = buf[:n]
	}
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// Contents reads a regular file Lookup would list. A symlink component is refused.
func Contents(root, rel string) ([]byte, error) {
	return ReadInto(root, rel, nil)
}

func rulesAt(abs, dir string) *ignore.Set {
	rules := map[string]*ignore.Set{}
	var load func(dir string) *ignore.Set
	load = func(dir string) *ignore.Set {
		if set, ok := rules[dir]; ok {
			return set
		}
		parent := ignore.Empty()
		if dir != "" {
			up := path.Dir(dir)
			if up == "." {
				up = ""
			}
			parent = load(up)
		}
		set := parent
		body, err := os.ReadFile(filepath.Join(abs, filepath.FromSlash(dir), ".gitignore"))
		if err == nil {
			set = parent.WithFile(dir, string(body))
		}
		rules[dir] = set
		return set
	}
	return load(dir)
}

// pathInside returns the absolute path of rel when every component is a
// real directory or a regular file under root. A symlink component is refused
// so a later open cannot follow it out of the worktree.
func pathInside(root, rel string) (string, bool) {
	if rel == "" || hasDotDot(rel) || strings.HasPrefix(rel, "/") || strings.Contains(rel, `\`) {
		return "", false
	}
	cur := root
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." {
			return "", false
		}
		next := filepath.Join(cur, part)
		info, err := os.Lstat(next)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return "", false
		}
		cur = next
	}
	return cur, true
}

func hasDotDot(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func contentHash(full string, size int64) ([]byte, error) {
	if size > maxHashBytes {
		return nil, nil
	}
	f, err := os.OpenFile(full, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 32<<10)
	probed := 0
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			if probed < binaryProbeLen {
				take := n
				if probed+take > binaryProbeLen {
					take = binaryProbeLen - probed
				}
				if bytes.Contains(buf[:take], []byte{0}) {
					return nil, nil
				}
				probed += take
			}
			if _, err := h.Write(buf[:n]); err != nil {
				return nil, err
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	return h.Sum(nil), nil
}
