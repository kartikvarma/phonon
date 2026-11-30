// Package vectors chunks symbols for embedding and stores their vectors in vectors.bin.
package vectors

import (
	"crypto/sha256"
	"strings"

	"phonon/internal/embed"
	"phonon/internal/store"
)

const (
	overlapTokens = 32
	windowLines   = 128
	windowOverlap = 16
)

// Chunk is one embedding input. Lines are 1-based and inclusive.
type Chunk struct {
	Hash      [32]byte
	FileID    uint32
	SymbolID  uint64
	StartLine int
	EndLine   int
	Tokens    int
	Text      string
}

var chunkKinds = map[string]bool{"func": true, "method": true, "class": true, "struct": true, "interface": true}

// Chunks splits one file into embedding inputs. Declarations with a known span become
// one chunk each, split into token-bounded line windows when longer than spec.MaxTokens.
// A file with no such declaration falls back to fixed 128-line windows.
func Chunks(spec embed.ModelSpec, fileID uint32, path string, src []byte, syms []store.Symbol, count func(string) int) []Chunk {
	lines := strings.Split(string(src), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil
	}
	mk := func(sym store.Symbol, start, end int) Chunk {
		text := spec.FormatDoc(path, sym.Name, strings.Join(lines[start-1:end], "\n"))
		return Chunk{
			Hash:      sha256.Sum256([]byte(spec.ID + "\x00" + text)),
			FileID:    fileID,
			SymbolID:  sym.ID,
			StartLine: start,
			EndLine:   end,
			Tokens:    count(text),
			Text:      text,
		}
	}
	var out []Chunk
	for _, sym := range syms {
		if !sym.SpanKnown || !chunkKinds[sym.Kind] || sym.FileID != fileID {
			continue
		}
		start, end := max(sym.StartLine, 1), min(sym.EndLine, len(lines))
		if start > end {
			continue
		}
		if c := mk(sym, start, end); c.Tokens <= spec.MaxTokens || start == end {
			out = append(out, c)
			continue
		}
		// ponytail: line windows, not child AST blocks; store.Symbol has no child spans.
		for s := start; ; {
			e := s
			for e < end && mk(sym, s, e+1).Tokens <= spec.MaxTokens {
				e++
			}
			out = append(out, mk(sym, s, e))
			if e == end {
				break
			}
			next := e
			for next > s+1 && count(strings.Join(lines[next-1:e], "\n")) < overlapTokens {
				next--
			}
			s = max(next, s+1)
		}
	}
	if len(out) > 0 {
		return out
	}
	for s := 1; ; s += windowLines - windowOverlap {
		e := min(s+windowLines-1, len(lines))
		out = append(out, mk(store.Symbol{}, s, e))
		if e == len(lines) {
			return out
		}
	}
}
