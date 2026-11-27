// Package tokens provides native BPE tokenization, AST-pruned context packing,
// and deterministic token ID export.
package tokens

import (
	"fmt"
	"os"
	"sync"

	"github.com/tiktoken-go/tokenizer"
)

// DefaultEncoding is the default BPE vocabulary used when none is specified.
const DefaultEncoding = "o200k_base"

// Tokenizer encodes and decodes UTF-8 text into BPE token IDs offline.
type Tokenizer interface {
	Encoding() string
	Count(text string) int
	Encode(text string) []uint32
	Decode(ids []uint32) string
}

type codecTokenizer struct {
	name  string
	codec tokenizer.Codec
}

func (t *codecTokenizer) Encoding() string { return t.name }

func (t *codecTokenizer) Count(text string) int {
	if text == "" {
		return 0
	}
	n, err := t.codec.Count(text)
	if err != nil {
		return len(t.Encode(text))
	}
	return n
}

func (t *codecTokenizer) Encode(text string) []uint32 {
	if text == "" {
		return nil
	}
	raw, _, err := t.codec.Encode(text)
	if err != nil || len(raw) == 0 {
		return nil
	}
	out := make([]uint32, len(raw))
	for i, id := range raw {
		out[i] = uint32(id)
	}
	return out
}

func (t *codecTokenizer) Decode(ids []uint32) string {
	if len(ids) == 0 {
		return ""
	}
	raw := make([]uint, len(ids))
	for i, id := range ids {
		raw[i] = uint(id)
	}
	text, err := t.codec.Decode(raw)
	if err != nil {
		return ""
	}
	return text
}

var (
	o200kOnce sync.Once
	o200kTok  Tokenizer
	o200kErr  error

	cl100kOnce sync.Once
	cl100kTok  Tokenizer
	cl100kErr  error
)

func getO200k() (Tokenizer, error) {
	o200kOnce.Do(func() {
		c, err := tokenizer.Get(tokenizer.O200kBase)
		if err != nil {
			o200kErr = err
			return
		}
		o200kTok = &codecTokenizer{name: "o200k_base", codec: c}
	})
	return o200kTok, o200kErr
}

func getCl100k() (Tokenizer, error) {
	cl100kOnce.Do(func() {
		c, err := tokenizer.Get(tokenizer.Cl100kBase)
		if err != nil {
			cl100kErr = err
			return
		}
		cl100kTok = &codecTokenizer{name: "cl100k_base", codec: c}
	})
	return cl100kTok, cl100kErr
}

// Default returns the cached o200k_base tokenizer.
func Default() Tokenizer {
	tok, err := getO200k()
	if err != nil {
		panic(fmt.Sprintf("tokens: load %s: %v", DefaultEncoding, err))
	}
	return tok
}

// Open returns a Tokenizer for "o200k_base" (or ""), "cl100k_base", or a local
// HuggingFace tokenizer.json file path. It never opens the network.
func Open(spec string) (Tokenizer, error) {
	switch spec {
	case "", "o200k_base":
		return getO200k()
	case "cl100k_base":
		return getCl100k()
	default:
		info, err := os.Stat(spec)
		if err != nil {
			return nil, fmt.Errorf("unknown tokenizer %q: %w", spec, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("tokenizer path %q is not a regular file", spec)
		}
		return openHFTokenizerJSON(spec)
	}
}
