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
func Artifacts(model string) []Artifact {
	if model != "gemma2" && model != "qwen3" {
		return nil
	}
	lib := "libonnxruntime.so"
	if runtime.GOOS == "darwin" {
		lib = "libonnxruntime.dylib"
	}
	return []Artifact{
		{Name: lib},
		{Name: "model.onnx"},
		{Name: "model.onnx.data"},
		{Name: "tokenizer.json"},
	}
}
