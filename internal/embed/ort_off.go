//go:build noembed

package embed

import "fmt"

func OpenBackend(spec ModelSpec, cacheDir string, log func(string)) (Backend, error) {
	return nil, fmt.Errorf("embeddings disabled")
}
