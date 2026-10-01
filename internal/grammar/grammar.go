// Package grammar loads pinned tree-sitter parsers into the user cache.
// A binary built with -tags notreesitter, and every test binary, uses the regex outline.
package grammar

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"context-engine/internal/symbols"
)

// PackVersion is the pinned tree-sitter-language-pack release.
const PackVersion = "1.20.0"

// CacheDir is os.UserCacheDir()/context-engine/grammars/<pack version>.
func CacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "context-engine", "grammars", PackVersion), nil
}

// Cache prepares parsers for the extensions present in one worktree.
// Extract kind is regex, tags, notags, or failed.
type Cache interface {
	Start(exts []string)
	Finish(ctx context.Context) (unavailable []string)
	Downloading() string
	Extract(path string, src []byte) (kind string, caps []symbols.Capture, err error)
}

// Outline never downloads. Every file uses the regex outline.
type Outline struct{}

func (Outline) Start([]string) {}

func (Outline) Finish(context.Context) []string { return nil }

func (Outline) Downloading() string { return "" }

func (Outline) Extract(string, []byte) (string, []symbols.Capture, error) {
	return "regex", nil, nil
}

// Default is the pinned pack, except in tests and notreesitter builds.
func Default() Cache {
	if strings.HasSuffix(os.Args[0], ".test") {
		return Outline{}
	}
	return newPack()
}
