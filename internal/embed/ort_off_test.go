//go:build noembed

package embed

import "testing"

func TestEmbeddingsDisabled(t *testing.T) {
	if EmbeddingsEnabled() {
		t.Fatal("embeddings enabled")
	}
}
