//go:build !noembed

package embed

import (
	"fmt"
	"unsafe"

	"github.com/ebitengine/purego"
)

// ONNX Runtime C API constants verified against onnxruntime_c_api.h (ORT 1.23.2,
// ORT_API_VERSION 23). Requesting version 17 keeps compatibility across ORT 1.17+.
const (
	ortAPIVersion   uint32 = 17
	ortAPITableSize        = 260
)

// 0-based function pointer slot indices in struct OrtApi.
const (
	slotGetErrorCode                         = 1
	slotGetErrorMessage                      = 2
	slotCreateEnv                            = 3
	slotCreateSession                        = 7
	slotRun                                  = 9
	slotCreateSessionOptions                 = 10
	slotSetSessionGraphOptimizationLevel     = 23
	slotSetIntraOpNumThreads                 = 24
	slotSessionGetInputCount                 = 30
	slotSessionGetOutputCount                = 31
	slotSessionGetInputTypeInfo              = 33
	slotSessionGetOutputTypeInfo             = 34
	slotSessionGetInputName                  = 36
	slotSessionGetOutputName                 = 37
	slotCreateTensorWithDataAsOrtValue       = 49
	slotGetTensorMutableData                 = 51
	slotCastTypeInfoToTensorInfo             = 55
	slotGetTensorElementType                 = 60
	slotGetDimensionsCount                   = 61
	slotGetDimensions                        = 62
	slotGetTensorShapeElementCount           = 64
	slotGetTensorTypeAndShape                = 65
	slotCreateCpuMemoryInfo                  = 69
	slotAllocatorFree                        = 76
	slotGetAllocatorWithDefaultOptions       = 78
	slotReleaseEnv                           = 92
	slotReleaseStatus                        = 93
	slotReleaseMemoryInfo                    = 94
	slotReleaseSession                       = 95
	slotReleaseValue                         = 96
	slotReleaseTypeInfo                      = 98
	slotReleaseTensorTypeAndShapeInfo        = 99
	slotReleaseSessionOptions                = 100
	slotSessionOptionsAppendExecutionProvROC = 153
	slotSessionOptionsAppendExecutionProvCUDA    = 204
	slotCreateCUDAProviderOptions              = 205
	slotReleaseCUDAProviderOptions             = 208
	slotSessionOptionsAppendExecutionProvMIGraphX = 209
	slotSessionOptionsAppendExecutionProv      = 216
	slotCreateROCMProviderOptions            = 255
	slotReleaseROCMProviderOptions           = 258
)

const (
	ortLoggingLevelError int32 = 3
	ortEnableAll         int32 = 99
	ortArenaAllocator    int32 = 1
	ortMemTypeDefault    int32 = 0

	onnxElemFloat   int32 = 1
	onnxElemInt64   int32 = 7
	onnxElemFloat16 int32 = 10
)

type ortAPI struct {
	handle uintptr

	getErrorCode    func(status uintptr) int32
	getErrorMessage func(status uintptr) string
	releaseStatus   func(status uintptr)

	createEnv  func(level int32, logID string, out *uintptr) uintptr
	releaseEnv func(env uintptr)

	createSessionOptions func(out *uintptr) uintptr
	releaseSessionOpts   func(opts uintptr)
	setGraphOptLevel     func(opts uintptr, level int32) uintptr
	setIntraOpThreads    func(opts uintptr, threads int32) uintptr

	appendEP        func(opts uintptr, name string, keys, vals uintptr, numKeys uintptr) uintptr
	createCUDAOpts  func(out *uintptr) uintptr
	appendCUDAV2    func(opts uintptr, cudaOpts uintptr) uintptr
	releaseCUDAOpts func(cudaOpts uintptr)
	appendMIGraphX  func(opts uintptr, migOpts unsafe.Pointer) uintptr
	createROCMOpts  func(out *uintptr) uintptr
	appendROCM      func(opts uintptr, rocmOpts uintptr) uintptr
	releaseROCMOpts func(rocmOpts uintptr)

	createSession  func(env uintptr, modelPath string, opts uintptr, out *uintptr) uintptr
	releaseSession func(sess uintptr)

	getInputCount      func(sess uintptr, out *uintptr) uintptr
	getOutputCount     func(sess uintptr, out *uintptr) uintptr
	getInputName       func(sess uintptr, idx uintptr, alloc uintptr, out **byte) uintptr
	getOutputName      func(sess uintptr, idx uintptr, alloc uintptr, out **byte) uintptr
	getInputTypeInfo   func(sess uintptr, idx uintptr, out *uintptr) uintptr
	getOutputTypeInfo  func(sess uintptr, idx uintptr, out *uintptr) uintptr
	castToTensorInfo   func(typeInfo uintptr, out *uintptr) uintptr
	getTensorElemType  func(info uintptr, out *int32) uintptr
	getDimsCount       func(info uintptr, out *uintptr) uintptr
	getDims            func(info uintptr, dims *int64, count uintptr) uintptr
	getShapeElemCount  func(info uintptr, out *uintptr) uintptr
	getTensorTypeShape func(val uintptr, out *uintptr) uintptr
	releaseTypeInfo    func(info uintptr)
	releaseTensorInfo  func(info uintptr)

	getDefaultAlloc  func(out *uintptr) uintptr
	allocatorFree    func(alloc uintptr, ptr unsafe.Pointer) uintptr
	createCPUMemInfo func(allocType int32, memType int32, out *uintptr) uintptr
	releaseMemInfo   func(info uintptr)

	createTensor  func(memInfo uintptr, data unsafe.Pointer, dataLen uintptr, shape *int64, shapeLen uintptr, elemType int32, out *uintptr) uintptr
	getTensorData func(val uintptr, out **float32) uintptr
	releaseValue  func(val uintptr)
	run           func(sess uintptr, runOpts uintptr, inNames **byte, inputs *uintptr, inLen uintptr, outNames **byte, outLen uintptr, outputs *uintptr) uintptr
}

func loadORTAPI(path string) (*ortAPI, error) {
	handle, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("onnx runtime %s: %w", path, err)
	}
	closeOnErr := true
	defer func() {
		if closeOnErr {
			_ = purego.Dlclose(handle)
		}
	}()

	sym, err := purego.Dlsym(handle, "OrtGetApiBase")
	if err != nil {
		return nil, fmt.Errorf("onnx runtime %s: OrtGetApiBase: %w", path, err)
	}
	var getAPIBase func() *[2]uintptr
	purego.RegisterFunc(&getAPIBase, sym)
	base := getAPIBase()
	if base == nil || base[0] == 0 {
		return nil, fmt.Errorf("onnx runtime %s: OrtGetApiBase returned nil", path)
	}

	var getAPI func(uint32) *[ortAPITableSize]uintptr
	purego.RegisterFunc(&getAPI, base[0])
	table := getAPI(ortAPIVersion)
	if table == nil {
		return nil, fmt.Errorf("onnx runtime %s: GetApi(%d) returned nil", path, ortAPIVersion)
	}

	api := &ortAPI{handle: handle}
	bindReq := func(fptr any, slot int, name string) error {
		fn := table[slot]
		if fn == 0 {
			return fmt.Errorf("onnx runtime %s: missing OrtApi slot %s (%d)", path, name, slot)
		}
		purego.RegisterFunc(fptr, fn)
		return nil
	}
	bindOpt := func(fptr any, slot int) {
		if fn := table[slot]; fn != 0 {
			purego.RegisterFunc(fptr, fn)
		}
	}

	reqs := []struct {
		fptr any
		slot int
		name string
	}{
		{&api.getErrorCode, slotGetErrorCode, "GetErrorCode"},
		{&api.getErrorMessage, slotGetErrorMessage, "GetErrorMessage"},
		{&api.releaseStatus, slotReleaseStatus, "ReleaseStatus"},
		{&api.createEnv, slotCreateEnv, "CreateEnv"},
		{&api.releaseEnv, slotReleaseEnv, "ReleaseEnv"},
		{&api.createSessionOptions, slotCreateSessionOptions, "CreateSessionOptions"},
		{&api.releaseSessionOpts, slotReleaseSessionOptions, "ReleaseSessionOptions"},
		{&api.setGraphOptLevel, slotSetSessionGraphOptimizationLevel, "SetSessionGraphOptimizationLevel"},
		{&api.setIntraOpThreads, slotSetIntraOpNumThreads, "SetIntraOpNumThreads"},
		{&api.createSession, slotCreateSession, "CreateSession"},
		{&api.releaseSession, slotReleaseSession, "ReleaseSession"},
		{&api.getInputCount, slotSessionGetInputCount, "SessionGetInputCount"},
		{&api.getOutputCount, slotSessionGetOutputCount, "SessionGetOutputCount"},
		{&api.getInputName, slotSessionGetInputName, "SessionGetInputName"},
		{&api.getOutputName, slotSessionGetOutputName, "SessionGetOutputName"},
		{&api.getInputTypeInfo, slotSessionGetInputTypeInfo, "SessionGetInputTypeInfo"},
		{&api.getOutputTypeInfo, slotSessionGetOutputTypeInfo, "SessionGetOutputTypeInfo"},
		{&api.castToTensorInfo, slotCastTypeInfoToTensorInfo, "CastTypeInfoToTensorInfo"},
		{&api.getTensorElemType, slotGetTensorElementType, "GetTensorElementType"},
		{&api.getDimsCount, slotGetDimensionsCount, "GetDimensionsCount"},
		{&api.getDims, slotGetDimensions, "GetDimensions"},
		{&api.getShapeElemCount, slotGetTensorShapeElementCount, "GetTensorShapeElementCount"},
		{&api.getTensorTypeShape, slotGetTensorTypeAndShape, "GetTensorTypeAndShape"},
		{&api.releaseTypeInfo, slotReleaseTypeInfo, "ReleaseTypeInfo"},
		{&api.releaseTensorInfo, slotReleaseTensorTypeAndShapeInfo, "ReleaseTensorTypeAndShapeInfo"},
		{&api.getDefaultAlloc, slotGetAllocatorWithDefaultOptions, "GetAllocatorWithDefaultOptions"},
		{&api.allocatorFree, slotAllocatorFree, "AllocatorFree"},
		{&api.createCPUMemInfo, slotCreateCpuMemoryInfo, "CreateCpuMemoryInfo"},
		{&api.releaseMemInfo, slotReleaseMemoryInfo, "ReleaseMemoryInfo"},
		{&api.createTensor, slotCreateTensorWithDataAsOrtValue, "CreateTensorWithDataAsOrtValue"},
		{&api.getTensorData, slotGetTensorMutableData, "GetTensorMutableData"},
		{&api.releaseValue, slotReleaseValue, "ReleaseValue"},
		{&api.run, slotRun, "Run"},
	}
	for _, r := range reqs {
		if err := bindReq(r.fptr, r.slot, r.name); err != nil {
			return nil, err
		}
	}

	bindOpt(&api.appendEP, slotSessionOptionsAppendExecutionProv)
	bindOpt(&api.createCUDAOpts, slotCreateCUDAProviderOptions)
	bindOpt(&api.appendCUDAV2, slotSessionOptionsAppendExecutionProvCUDA)
	bindOpt(&api.releaseCUDAOpts, slotReleaseCUDAProviderOptions)
	bindOpt(&api.appendMIGraphX, slotSessionOptionsAppendExecutionProvMIGraphX)
	bindOpt(&api.createROCMOpts, slotCreateROCMProviderOptions)
	bindOpt(&api.appendROCM, slotSessionOptionsAppendExecutionProvROC)
	bindOpt(&api.releaseROCMOpts, slotReleaseROCMProviderOptions)

	closeOnErr = false
	return api, nil
}

func (a *ortAPI) statusErr(op string, status uintptr) error {
	if status == 0 {
		return nil
	}
	msg := a.getErrorMessage(status)
	a.releaseStatus(status)
	return fmt.Errorf("ort %s: %s", op, msg)
}

type ortMIGraphXProviderOptions struct {
	deviceID                  int32
	fp16Enable                int32
	fp8Enable                 int32
	int8Enable                int32
	useNativeCalibrationTable int32
	int8CalibrationTableName  uintptr
	saveCompiledModel         int32
	saveModelPath             uintptr
	loadCompiledModel         int32
	loadModelPath             uintptr
	exhaustiveTune            bool
	memLimit                  uintptr
	arenaExtendStrategy       int32
}

func (a *ortAPI) appendExecutionProvider(opts uintptr, provider string) error {
	switch provider {
	case "CPU":
		return nil
	case "CoreML", "OpenVINO":
		if a.appendEP == nil {
			return fmt.Errorf("ort %s: SessionOptionsAppendExecutionProvider unavailable", provider)
		}
		return a.statusErr("append "+provider, a.appendEP(opts, provider, 0, 0, 0))
	case "CUDA":
		if a.createCUDAOpts == nil || a.appendCUDAV2 == nil || a.releaseCUDAOpts == nil {
			return fmt.Errorf("ort CUDA: provider options unavailable")
		}
		var cudaOpts uintptr
		if err := a.statusErr("CreateCUDAProviderOptions", a.createCUDAOpts(&cudaOpts)); err != nil {
			return err
		}
		defer a.releaseCUDAOpts(cudaOpts)
		return a.statusErr("append CUDA", a.appendCUDAV2(opts, cudaOpts))
	case "MIGraphX":
		if a.appendMIGraphX == nil {
			return fmt.Errorf("ort MIGraphX: provider unavailable")
		}
		migOpts := ortMIGraphXProviderOptions{memLimit: ^uintptr(0)}
		return a.statusErr("append MIGraphX", a.appendMIGraphX(opts, unsafe.Pointer(&migOpts)))
	case "ROCm":
		if a.createROCMOpts == nil || a.appendROCM == nil || a.releaseROCMOpts == nil {
			return fmt.Errorf("ort ROCm: provider options unavailable")
		}
		var rocmOpts uintptr
		if err := a.statusErr("CreateROCMProviderOptions", a.createROCMOpts(&rocmOpts)); err != nil {
			return err
		}
		defer a.releaseROCMOpts(rocmOpts)
		return a.statusErr("append ROCm", a.appendROCM(opts, rocmOpts))
	default:
		return fmt.Errorf("unsupported execution provider %q", provider)
	}
}

func cstrToGo(p *byte) string {
	if p == nil {
		return ""
	}
	var buf []byte
	for i := 0; ; i++ {
		b := *(*byte)(unsafe.Add(unsafe.Pointer(p), i))
		if b == 0 {
			return string(buf)
		}
		buf = append(buf, b)
	}
}

func goToCStr(s string) []byte {
	b := make([]byte, len(s)+1)
	copy(b, s)
	return b
}
