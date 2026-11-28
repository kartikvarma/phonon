package embed

import (
	"fmt"
	"math"
)

// ModelSpec is one row of the static embedding profile registry.
type ModelSpec struct {
	ID            string
	Quantization  string
	Quantizations []string
	Pooling       string
	QueryPrefix   string
	DocRaw        bool
	NativeDims    int
	DefaultDims   int
	MaxTokens     int
	MinRAMGB      int
	RequiresAccel bool
}

var profiles = map[string]ModelSpec{
	"gemma2": {
		ID:            "gemma2",
		Quantization:  "q8",
		Quantizations: []string{"q8", "q4"},
		Pooling:       "mean",
		QueryPrefix:   "task: code retrieval | query: ",
		NativeDims:    768,
		DefaultDims:   256,
		MaxTokens:     2048,
		MinRAMGB:      4,
	},
	"qwen3": {
		ID:            "qwen3",
		Quantization:  "q8",
		Quantizations: []string{"q8"},
		Pooling:       "last",
		QueryPrefix:   "Instruct: Given a code search query, retrieve relevant code snippets and symbols that answer the query\nQuery: ",
		DocRaw:        true,
		NativeDims:    1024,
		DefaultDims:   256,
		MaxTokens:     2048,
		MinRAMGB:      16,
		RequiresAccel: true,
	},
	"none": {ID: "none"},
}

// Lookup returns a profile. An empty id is gemma2.
func Lookup(id string) (ModelSpec, error) {
	if id == "" {
		id = "gemma2"
	}
	spec, ok := profiles[id]
	if !ok {
		return ModelSpec{}, fmt.Errorf("unknown model %q", id)
	}
	return spec, nil
}

// FormatQuery prepends the profile's query prefix.
func (s ModelSpec) FormatQuery(query string) string {
	return s.QueryPrefix + query
}

// FormatDoc renders a document chunk. qwen3 leaves the chunk text unchanged.
func (s ModelSpec) FormatDoc(path, symbol, code string) string {
	if s.DocRaw {
		return code
	}
	return "title: " + path + ":" + symbol + " | text: " + code
}

// CheckQuantization rejects weight types the profile cannot run.
func (s ModelSpec) CheckQuantization(q string) error {
	if len(s.Quantizations) == 0 {
		return fmt.Errorf("embeddings disabled")
	}
	for _, allowed := range s.Quantizations {
		if q == allowed {
			return nil
		}
	}
	return fmt.Errorf("%s rejects quantization %q", s.ID, q)
}

// Allowed reports whether this profile may be selected for the machine.
func (s ModelSpec) Allowed(ramGB int, accel bool) bool {
	if s.ID == "none" {
		return true
	}
	if ramGB < s.MinRAMGB {
		return false
	}
	return !s.RequiresAccel || accel
}

// Pool reduces token states to one L2-normalized vector of dims.
// A non-positive dims uses DefaultDims. mask selects tokens; a nil mask keeps every row.
func (s ModelSpec) Pool(hidden [][]float32, mask []bool, dims int) ([]float32, error) {
	if s.Pooling == "" {
		return nil, fmt.Errorf("embeddings disabled")
	}
	if dims <= 0 {
		dims = s.DefaultDims
	}
	if dims > s.NativeDims {
		return nil, fmt.Errorf("dims %d exceed native %d", dims, s.NativeDims)
	}
	var row []float32
	var err error
	switch s.Pooling {
	case "mean":
		row, err = meanPool(hidden, mask, s.NativeDims)
	case "last":
		row, err = lastPool(hidden, mask, s.NativeDims)
	default:
		return nil, fmt.Errorf("unknown pooling %q", s.Pooling)
	}
	if err != nil {
		return nil, err
	}
	return normalize(row[:dims]), nil
}

func keep(i int, mask []bool) bool {
	if mask == nil {
		return true
	}
	return i < len(mask) && mask[i]
}

func maskFits(hidden [][]float32, mask []bool) error {
	if mask != nil && len(mask) != len(hidden) {
		return fmt.Errorf("mask length %d, want %d tokens", len(mask), len(hidden))
	}
	return nil
}

func meanPool(hidden [][]float32, mask []bool, width int) ([]float32, error) {
	if err := maskFits(hidden, mask); err != nil {
		return nil, err
	}
	acc := make([]float64, width)
	n := 0
	for i, row := range hidden {
		if !keep(i, mask) {
			continue
		}
		if len(row) != width {
			return nil, fmt.Errorf("token %d has %d dims, want %d", i, len(row), width)
		}
		for d, x := range row {
			acc[d] += float64(x)
		}
		n++
	}
	if n == 0 {
		return nil, fmt.Errorf("no tokens to pool")
	}
	scale := 1 / float64(n)
	out := make([]float32, width)
	for d := range acc {
		out[d] = float32(acc[d] * scale)
	}
	return out, nil
}

func lastPool(hidden [][]float32, mask []bool, width int) ([]float32, error) {
	if err := maskFits(hidden, mask); err != nil {
		return nil, err
	}
	for i := len(hidden) - 1; i >= 0; i-- {
		if !keep(i, mask) {
			continue
		}
		row := hidden[i]
		if len(row) != width {
			return nil, fmt.Errorf("token %d has %d dims, want %d", i, len(row), width)
		}
		out := make([]float32, width)
		copy(out, row)
		return out, nil
	}
	return nil, fmt.Errorf("no tokens to pool")
}

func normalize(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	out := make([]float32, len(v))
	if sum == 0 {
		return out
	}
	inv := float32(1 / math.Sqrt(sum))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}
