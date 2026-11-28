package embed

import "runtime"

// ortVersion is the ONNX Runtime release prefetch installs and ort.go loads.
const ortVersion = "1.27.0"

// Artifact is one pinned download. An empty SHA256 is a programming error.
type Artifact struct {
	Name   string
	URL    string
	SHA256 string
}

// Artifacts is the download table for model. URL and SHA256 stay empty until pinned.
// model.onnx_data matches the weights name in the embeddings design.
func Artifacts(model string) []Artifact {
	if model == "" {
		return nil
	}
	spec, err := Lookup(model)
	if err != nil || spec.ID == "none" {
		return nil
	}
	lib := "libonnxruntime.so"
	if runtime.GOOS == "darwin" {
		lib = "libonnxruntime.dylib"
	}
	return []Artifact{
		{Name: lib},
		{Name: "model.onnx"},
		{Name: "model.onnx_data"},
		{Name: "tokenizer.json"},
	}
}

// Pinned reports whether every artifact for model has a URL and a SHA-256 digest.
func Pinned(model string) bool {
	arts := Artifacts(model)
	if len(arts) == 0 {
		return false
	}
	for _, a := range arts {
		if a.URL == "" || a.SHA256 == "" {
			return false
		}
	}
	return true
}
