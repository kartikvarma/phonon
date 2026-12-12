//go:build !noembed

package embed

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// ORTLibPath returns the expected path to the cached ONNX Runtime shared library.
func ORTLibPath(cacheDir string) string { return ortLibPath(cacheDir) }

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
	tok      *modelTokenizer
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
	tok, err := openModelTokenizer(tokPath)
	if err != nil {
		return nil, err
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
		tok:      tok,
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
	case "CUDA", "MIGraphX", "ROCm":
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
	if len(inputs) == 0 {
		return nil, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, fmt.Errorf("backend closed")
	}

	inputIDs, attnMask, masks, seqLen := encodeBatch(b.tok, inputs, b.spec.MaxTokens)
	batchSize := len(inputs)
	seqShape := []int64{int64(batchSize), int64(seqLen)}

	var tokenTypeIDs []int64
	var posIDs []int64
	var dummyKV uint32
	var keepAlive []any

	inNames := make([]*byte, len(b.inputs))
	inVals := make([]uintptr, len(b.inputs))
	defer func() {
		for _, v := range inVals {
			if v != 0 {
				b.api.releaseValue(v)
			}
		}
	}()

	for i, in := range b.inputs {
		inNames[i] = &in.cName[0]
		var dataPtr unsafe.Pointer
		var dataLen uintptr
		var shape []int64
		elemType := onnxElemInt64

		switch {
		case in.name == "input_ids":
			shape = seqShape
			dataPtr = unsafe.Pointer(&inputIDs[0])
			dataLen = uintptr(len(inputIDs) * 8)
		case in.name == "attention_mask":
			shape = seqShape
			dataPtr = unsafe.Pointer(&attnMask[0])
			dataLen = uintptr(len(attnMask) * 8)
		case in.name == "token_type_ids":
			if tokenTypeIDs == nil {
				tokenTypeIDs = make([]int64, len(inputIDs))
			}
			shape = seqShape
			dataPtr = unsafe.Pointer(&tokenTypeIDs[0])
			dataLen = uintptr(len(tokenTypeIDs) * 8)
		case in.name == "position_ids":
			if posIDs == nil {
				posIDs = make([]int64, len(inputIDs))
				for bi := 0; bi < batchSize; bi++ {
					base := bi * seqLen
					for tj := 0; tj < seqLen; tj++ {
						posIDs[base+tj] = int64(tj)
					}
				}
			}
			shape = seqShape
			dataPtr = unsafe.Pointer(&posIDs[0])
			dataLen = uintptr(len(posIDs) * 8)
		case strings.HasPrefix(in.name, "past_key_values."):
			shape = make([]int64, len(in.dims))
			for di, d := range in.dims {
				if di == 0 && d < 0 {
					shape[di] = int64(batchSize)
				} else if d < 0 {
					shape[di] = 0
				} else {
					shape[di] = d
				}
			}
			elemType = in.elemType
			if elemType == 0 {
				elemType = onnxElemFloat
			}
			dataPtr = unsafe.Pointer(&dummyKV)
			dataLen = 0
		default:
			return nil, fmt.Errorf("ort unsupported model input %q", in.name)
		}

		keepAlive = append(keepAlive, shape)
		var val uintptr
		err := b.api.statusErr("CreateTensorWithDataAsOrtValue", b.api.createTensor(
			b.memInfo, dataPtr, dataLen, &shape[0], uintptr(len(shape)), elemType, &val,
		))
		if err != nil {
			return nil, err
		}
		inVals[i] = val
	}

	outName := &b.output.cName[0]
	var outVal uintptr
	defer func() {
		if outVal != 0 {
			b.api.releaseValue(outVal)
		}
	}()

	err := b.api.statusErr("Run", b.api.run(
		b.session, 0, &inNames[0], &inVals[0], uintptr(len(inVals)), &outName, 1, &outVal,
	))
	runtime.KeepAlive(inputIDs)
	runtime.KeepAlive(attnMask)
	runtime.KeepAlive(tokenTypeIDs)
	runtime.KeepAlive(posIDs)
	runtime.KeepAlive(seqShape)
	runtime.KeepAlive(inNames)
	runtime.KeepAlive(inVals)
	runtime.KeepAlive(outName)
	runtime.KeepAlive(keepAlive)
	runtime.KeepAlive(&dummyKV)
	if err != nil {
		return nil, err
	}
	if outVal == 0 {
		return nil, fmt.Errorf("ort run returned nil output")
	}

	var shapeInfo uintptr
	if err := b.api.statusErr("GetTensorTypeAndShape", b.api.getTensorTypeShape(outVal, &shapeInfo)); err != nil {
		return nil, err
	}
	defer b.api.releaseTensorInfo(shapeInfo)

	var outType int32
	if err := b.api.statusErr("GetTensorElementType", b.api.getTensorElemType(shapeInfo, &outType)); err != nil {
		return nil, err
	}
	if outType != onnxElemFloat {
		return nil, fmt.Errorf("ort output element type %d, want float32 (%d)", outType, onnxElemFloat)
	}

	var dimsCount uintptr
	if err := b.api.statusErr("GetDimensionsCount", b.api.getDimsCount(shapeInfo, &dimsCount)); err != nil {
		return nil, err
	}
	dims := make([]int64, int(dimsCount))
	if dimsCount > 0 {
		if err := b.api.statusErr("GetDimensions", b.api.getDims(shapeInfo, &dims[0], dimsCount)); err != nil {
			return nil, err
		}
	}
	var elemCount uintptr
	if err := b.api.statusErr("GetTensorShapeElementCount", b.api.getShapeElemCount(shapeInfo, &elemCount)); err != nil {
		return nil, err
	}

	var dataPtr *float32
	if err := b.api.statusErr("GetTensorMutableData", b.api.getTensorData(outVal, &dataPtr)); err != nil {
		return nil, err
	}
	if dataPtr == nil && elemCount > 0 {
		return nil, fmt.Errorf("ort output tensor has nil data")
	}
	flat := unsafe.Slice(dataPtr, int(elemCount))

	return poolBatchOutput(b.spec, flat, dims, masks, batchSize, seqLen)
}

func poolBatchOutput(spec ModelSpec, flat []float32, dims []int64, masks [][]bool, batchSize, seqLen int) ([][]float32, error) {
	width := spec.NativeDims
	out := make([][]float32, batchSize)
	switch len(dims) {
	case 3:
		if int(dims[0]) != batchSize || int(dims[1]) != seqLen || int(dims[2]) != width {
			return nil, fmt.Errorf("ort 3D output shape %v, want [%d %d %d]", dims, batchSize, seqLen, width)
		}
		if len(flat) < batchSize*seqLen*width {
			return nil, fmt.Errorf("ort output elements %d < %d", len(flat), batchSize*seqLen*width)
		}
		hidden := make([][]float32, seqLen)
		for i := 0; i < batchSize; i++ {
			base := i * seqLen * width
			for t := 0; t < seqLen; t++ {
				off := base + t*width
				hidden[t] = flat[off : off+width]
			}
			vec, err := spec.Pool(hidden, masks[i], spec.DefaultDims)
			if err != nil {
				return nil, err
			}
			out[i] = vec
		}
		return out, nil
	case 2:
		if int(dims[0]) != batchSize || int(dims[1]) != width {
			return nil, fmt.Errorf("ort 2D output shape %v, want [%d %d]", dims, batchSize, width)
		}
		if len(flat) < batchSize*width {
			return nil, fmt.Errorf("ort output elements %d < %d", len(flat), batchSize*width)
		}
		row := make([][]float32, 1)
		for i := 0; i < batchSize; i++ {
			off := i * width
			row[0] = flat[off : off+width]
			vec, err := spec.Pool(row, nil, spec.DefaultDims)
			if err != nil {
				return nil, err
			}
			out[i] = vec
		}
		return out, nil
	default:
		return nil, fmt.Errorf("ort unsupported output rank %d (%v)", len(dims), dims)
	}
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
