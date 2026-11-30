//go:build !noembed

package embed

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// EmbeddingsEnabled is false when the binary is built with -tags noembed.
func EmbeddingsEnabled() bool { return true }

func ortLibName() string {
	if runtime.GOOS == "darwin" {
		return "libonnxruntime.dylib"
	}
	return "libonnxruntime.so"
}

func ortLibPath(cacheDir string) string {
	return filepath.Join(cacheDir, "runtime", ortVersion, ortLibName())
}

func modelFilePath(cacheDir, modelID string) (string, error) {
	dir := filepath.Join(cacheDir, "models", modelID)
	q := filepath.Join(dir, "model_quantized.onnx")
	if _, err := os.Stat(q); err == nil {
		return q, nil
	}
	m := filepath.Join(dir, "model.onnx")
	if _, err := os.Stat(m); err == nil {
		return m, nil
	}
	return "", fmt.Errorf("model %s: %w", q, os.ErrNotExist)
}

type ortInputSpec struct {
	name     string
	cName    []byte
	elemType int32
	dims     []int64
}

type ortOutputSpec struct {
	name      string
	cName     []byte
	dimsCount int
}

type ortSessionBackend struct {
	mu       sync.Mutex
	closed   bool
	spec     ModelSpec
	provider string
	api      *ortAPI
	env      uintptr
	memInfo  uintptr
	session  uintptr
	inputs   []ortInputSpec
	output   ortOutputSpec
}

// OpenBackend loads ONNX Runtime dynamically, creates a session on the highest-priority
// available execution provider, and prepares the model for embedding inference.
func OpenBackend(spec ModelSpec, cacheDir string, log func(string)) (Backend, error) {
	if spec.ID == "" || spec.ID == "none" {
		return nil, fmt.Errorf("embeddings disabled")
	}
	if err := spec.CheckQuantization(spec.Quantization); err != nil {
		return nil, err
	}
	libPath := ortLibPath(cacheDir)
	if _, err := os.Stat(libPath); err != nil {
		return nil, fmt.Errorf("onnx runtime %s: %w", libPath, err)
	}
	api, err := loadORTAPI(libPath)
	if err != nil {
		return nil, err
	}

	var env, memInfo, session uintptr
	cleanup := true
	defer func() {
		if !cleanup {
			return
		}
		if session != 0 {
			api.releaseSession(session)
		}
		if memInfo != 0 {
			api.releaseMemInfo(memInfo)
		}
		if env != 0 {
			api.releaseEnv(env)
		}
		_ = purego.Dlclose(api.handle)
	}()

	modelPath, err := modelFilePath(cacheDir, spec.ID)
	if err != nil {
		return nil, err
	}
	tokPath := filepath.Join(cacheDir, "models", spec.ID, "tokenizer.json")
	if _, err := os.Stat(tokPath); err != nil {
		return nil, fmt.Errorf("%s: %w", tokPath, err)
	}

	if err := api.statusErr("CreateEnv", api.createEnv(ortLoggingLevelError, "phonon", &env)); err != nil {
		return nil, err
	}
	if err := api.statusErr("CreateCpuMemoryInfo", api.createCPUMemInfo(ortArenaAllocator, ortMemTypeDefault, &memInfo)); err != nil {
		return nil, err
	}

	provider, err := selectProvider(providersFor(runtime.GOOS, runtime.GOARCH), func(p string) error {
		var opts uintptr
		if err := api.statusErr("CreateSessionOptions", api.createSessionOptions(&opts)); err != nil {
			return err
		}
		defer api.releaseSessionOpts(opts)
		if err := api.statusErr("SetSessionGraphOptimizationLevel", api.setGraphOptLevel(opts, ortEnableAll)); err != nil {
			return err
		}
		if err := api.appendExecutionProvider(opts, p); err != nil {
			return err
		}
		var sess uintptr
		if err := api.statusErr("CreateSession", api.createSession(env, modelPath, opts, &sess)); err != nil {
			return err
		}
		session = sess
		return nil
	}, log)
	if err != nil {
		return nil, err
	}

	inputs, output, err := inspectSessionIO(api, session)
	if err != nil {
		return nil, err
	}

	cleanup = false
	return &ortSessionBackend{
		spec:     spec,
		provider: provider,
		api:      api,
		env:      env,
		memInfo:  memInfo,
		session:  session,
		inputs:   inputs,
		output:   output,
	}, nil
}

func inspectSessionIO(api *ortAPI, session uintptr) ([]ortInputSpec, ortOutputSpec, error) {
	var alloc uintptr
	if err := api.statusErr("GetAllocatorWithDefaultOptions", api.getDefaultAlloc(&alloc)); err != nil {
		return nil, ortOutputSpec{}, err
	}

	var inCount uintptr
	if err := api.statusErr("SessionGetInputCount", api.getInputCount(session, &inCount)); err != nil {
		return nil, ortOutputSpec{}, err
	}
	inputs := make([]ortInputSpec, 0, int(inCount))
	for i := uintptr(0); i < inCount; i++ {
		var cname *byte
		if err := api.statusErr("SessionGetInputName", api.getInputName(session, i, alloc, &cname)); err != nil {
			return nil, ortOutputSpec{}, err
		}
		name := cstrToGo(cname)
		_ = api.allocatorFree(alloc, unsafe.Pointer(cname))

		elemType, dims, err := readTensorMeta(api, session, true, i)
		if err != nil {
			return nil, ortOutputSpec{}, err
		}
		inputs = append(inputs, ortInputSpec{
			name:     name,
			cName:    goToCStr(name),
			elemType: elemType,
			dims:     dims,
		})
	}

	var outCount uintptr
	if err := api.statusErr("SessionGetOutputCount", api.getOutputCount(session, &outCount)); err != nil {
		return nil, ortOutputSpec{}, err
	}
	if outCount == 0 {
		return nil, ortOutputSpec{}, fmt.Errorf("ort session has no outputs")
	}
	outputs := make([]ortOutputSpec, 0, int(outCount))
	for i := uintptr(0); i < outCount; i++ {
		var cname *byte
		if err := api.statusErr("SessionGetOutputName", api.getOutputName(session, i, alloc, &cname)); err != nil {
			return nil, ortOutputSpec{}, err
		}
		name := cstrToGo(cname)
		_ = api.allocatorFree(alloc, unsafe.Pointer(cname))

		_, dims, err := readTensorMeta(api, session, false, i)
		if err != nil {
			return nil, ortOutputSpec{}, err
		}
		outputs = append(outputs, ortOutputSpec{
			name:      name,
			cName:     goToCStr(name),
			dimsCount: len(dims),
		})
	}

	chosen := outputs[0]
	hasHidden := false
	var hidden ortOutputSpec
	for _, out := range outputs {
		if out.name == "sentence_embedding" && out.dimsCount == 2 {
			chosen = out
			hasHidden = false
			break
		}
		if out.name == "last_hidden_state" && !hasHidden {
			hidden = out
			hasHidden = true
		}
	}
	if hasHidden {
		chosen = hidden
	}
	return inputs, chosen, nil
}

func readTensorMeta(api *ortAPI, session uintptr, isInput bool, idx uintptr) (int32, []int64, error) {
	var typeInfo uintptr
	if isInput {
		if err := api.statusErr("SessionGetInputTypeInfo", api.getInputTypeInfo(session, idx, &typeInfo)); err != nil {
			return 0, nil, err
		}
	} else {
		if err := api.statusErr("SessionGetOutputTypeInfo", api.getOutputTypeInfo(session, idx, &typeInfo)); err != nil {
			return 0, nil, err
		}
	}
	defer api.releaseTypeInfo(typeInfo)

	// CastTypeInfoToTensorInfo returns a borrowed pointer owned by typeInfo; do not release it.
	var tensorInfo uintptr
	if err := api.statusErr("CastTypeInfoToTensorInfo", api.castToTensorInfo(typeInfo, &tensorInfo)); err != nil {
		return 0, nil, err
	}
	if tensorInfo == 0 {
		return 0, nil, nil
	}

	var elemType int32
	if err := api.statusErr("GetTensorElementType", api.getTensorElemType(tensorInfo, &elemType)); err != nil {
		return 0, nil, err
	}
	var dimsCount uintptr
	if err := api.statusErr("GetDimensionsCount", api.getDimsCount(tensorInfo, &dimsCount)); err != nil {
		return 0, nil, err
	}
	var dims []int64
	if dimsCount > 0 {
		dims = make([]int64, int(dimsCount))
		if err := api.statusErr("GetDimensions", api.getDims(tensorInfo, &dims[0], dimsCount)); err != nil {
			return 0, nil, err
		}
	}
	return elemType, dims, nil
}

func acceleratorFor(provider string) string {
	switch provider {
	case "CoreML", "OpenVINO":
		return "npu"
	case "CUDA", "ROCm":
		return "gpu"
	case "CPU":
		return "cpu"
	default:
		return ""
	}
}

func (b *ortSessionBackend) Info() DeviceInfo {
	return DeviceInfo{
		Provider:    b.provider,
		Accelerator: acceleratorFor(b.provider),
		ModelID:     b.spec.ID,
		Dims:        b.spec.DefaultDims,
		MaxTokens:   b.spec.MaxTokens,
	}
}

func (b *ortSessionBackend) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, fmt.Errorf("backend closed")
	}
	return nil, fmt.Errorf("ort embed not implemented yet")
}

func (b *ortSessionBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	if b.session != 0 {
		b.api.releaseSession(b.session)
		b.session = 0
	}
	if b.memInfo != 0 {
		b.api.releaseMemInfo(b.memInfo)
		b.memInfo = 0
	}
	if b.env != 0 {
		b.api.releaseEnv(b.env)
		b.env = 0
	}
	if b.api != nil && b.api.handle != 0 {
		err := purego.Dlclose(b.api.handle)
		b.api.handle = 0
		return err
	}
	return nil
}
