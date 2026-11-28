package embed

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"phonon/internal/tokens"
)

// DeviceInfo describes the backend that produced a vector.
type DeviceInfo struct {
	Provider    string
	Accelerator string
	ModelID     string
	Dims        int
	MaxTokens   int
}

// Backend embeds text on a local runtime.
type Backend interface {
	Info() DeviceInfo
	Embed(ctx context.Context, inputs []string) ([][]float32, error)
	Close() error
}

// NewFakeBackend returns a deterministic backend. The none profile is rejected.
func NewFakeBackend(spec ModelSpec) (Backend, error) {
	if spec.ID == "" || spec.ID == "none" || spec.DefaultDims <= 0 {
		return nil, fmt.Errorf("embeddings disabled")
	}
	return &fakeBackend{spec: spec}, nil
}

type fakeBackend struct {
	spec ModelSpec
}

func (b *fakeBackend) Info() DeviceInfo {
	return DeviceInfo{
		Provider:    "fake",
		Accelerator: "none",
		ModelID:     b.spec.ID,
		Dims:        b.spec.DefaultDims,
		MaxTokens:   b.spec.MaxTokens,
	}
}

func (b *fakeBackend) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([][]float32, len(inputs))
	for i, text := range inputs {
		out[i] = hashUnit(text, b.spec.DefaultDims)
	}
	return out, nil
}

func (b *fakeBackend) Close() error { return nil }

func providersFor(goos, goarch string) []string {
	switch goos {
	case "darwin":
		if goarch == "arm64" {
			return []string{"CoreML", "CPU"}
		}
		return []string{"CPU"}
	case "linux":
		return []string{"CUDA", "ROCm", "OpenVINO", "CPU"}
	default:
		return []string{"CPU"}
	}
}

func selectProvider(providers []string, open func(string) error, log func(string)) (string, error) {
	var failed []string
	var last error
	for _, p := range providers {
		err := open(p)
		if err == nil {
			if p == "CPU" && len(failed) > 0 && log != nil {
				log(fmt.Sprintf("%s failed, using CPU", strings.Join(failed, ", ")))
			}
			return p, nil
		}
		last = err
		if p != "CPU" {
			failed = append(failed, p)
		}
	}
	if last == nil {
		last = fmt.Errorf("no execution provider")
	}
	return "", last
}

func poolHidden(spec ModelSpec, hidden [][]float32, mask []bool) ([]float32, error) {
	return spec.Pool(hidden, mask, spec.DefaultDims)
}

type runtimeBackend struct {
	spec     ModelSpec
	cacheDir string
}

func (b *runtimeBackend) Info() DeviceInfo {
	return DeviceInfo{
		ModelID:   b.spec.ID,
		Dims:      b.spec.DefaultDims,
		MaxTokens: b.spec.MaxTokens,
	}
}

func (b *runtimeBackend) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := filepath.Join(b.cacheDir, "models", b.spec.ID, "tokenizer.json")
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	tok, err := tokens.Open(path)
	if err != nil {
		return nil, err
	}
	_ = encodeQueries(b.spec, tok, inputs)
	return nil, fmt.Errorf("session unavailable")
}

func (b *runtimeBackend) Close() error { return nil }

func encodeQueries(spec ModelSpec, tok tokens.Tokenizer, inputs []string) [][]uint32 {
	out := make([][]uint32, len(inputs))
	for i, in := range inputs {
		out[i] = tok.Encode(spec.FormatQuery(in))
	}
	return out
}

func hashUnit(text string, dims int) []float32 {
	raw := make([]float32, dims)
	h := sha256.New()
	var n uint32
	var block []byte
	var ctr [4]byte
	for i := 0; i < dims; {
		binary.LittleEndian.PutUint32(ctr[:], n)
		n++
		h.Reset()
		_, _ = h.Write([]byte(text))
		_, _ = h.Write(ctr[:])
		block = h.Sum(block[:0])
		for _, b := range block {
			if i == dims {
				break
			}
			raw[i] = float32(int(b) - 128)
			i++
		}
	}
	return normalize(raw)
}
