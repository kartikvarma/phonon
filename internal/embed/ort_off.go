//go:build noembed

package embed

import "fmt"

// EmbeddingsEnabled is false when the binary is built with -tags noembed.
func EmbeddingsEnabled() bool { return false }

func OpenBackend(spec ModelSpec, cacheDir string, log func(string)) (Backend, error) {
	return nil, fmt.Errorf("embeddings disabled")
}
