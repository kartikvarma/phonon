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

	"context-engine/internal/ignore"
)

const (
	maxHashBytes   = 8 << 20
	binaryProbeLen = 8192
)

// File is one regular file under the walk root.
// Hash is nil when the file is larger than 8 MiB or its first 8192 bytes contain a NUL.
type File struct {
	Path string
	Size int64
	Hash []byte
}

// Walk lists regular files under root. Paths are slash-separated and relative
// to root. Symlinks are not followed. Directories named .git, .hg, .svn, and
// .context-engine are skipped. errors counts directories and files that could
// not be read. The walk does not invoke git.
func Walk(root string) ([]File, int, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, 0, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, 0, err
	}
	if !info.IsDir() {
		return nil, 0, fmt.Errorf("root is not a directory")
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
		file := File{Path: rel, Size: info.Size()}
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
	return files, errors, err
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
	f, err := os.Open(full)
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
