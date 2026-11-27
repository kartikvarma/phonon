//go:build !noembed

package embed

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ebitengine/purego"
)

const ortVersion = "1.27.0"

func ortLibName() string {
	if runtime.GOOS == "darwin" {
		return "libonnxruntime.dylib"
	}
	return "libonnxruntime.so"
}

func ortLibPath(cacheDir string) string {
	return filepath.Join(cacheDir, "runtime", ortVersion, ortLibName())
}

func OpenBackend(spec ModelSpec, cacheDir string, log func(string)) (Backend, error) {
	if spec.ID == "none" {
		return nil, fmt.Errorf("embeddings disabled")
	}
	if err := spec.CheckQuantization(spec.Quantization); err != nil {
		return nil, err
	}
	path := ortLibPath(cacheDir)
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("onnx runtime %s: %w", path, err)
	}
	handle, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("onnx runtime %s: %w", path, err)
	}
	// ponytail: no ORT session yet, close the handle and fail. Create the session in this function when inference lands.
	defer purego.Dlclose(handle)
	if _, err = selectProvider(providersFor(runtime.GOOS, runtime.GOARCH), func(string) error {
		return fmt.Errorf("session unavailable")
	}, log); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("session unavailable")
}
