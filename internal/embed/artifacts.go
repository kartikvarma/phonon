package embed

import "runtime"

// ortVersion is the ONNX Runtime release prefetch installs and ort.go loads.
const ortVersion = "1.23.2"

const (
	ortJarURL                  = "https://repo1.maven.org/maven2/com/microsoft/onnxruntime/onnxruntime/1.23.2/onnxruntime-1.23.2.jar"
	ortJarSHA256               = "e0ab4a1af57d2da09097202f2dfd691e390c82e81183314788ccde4cf7c3cc38"
	ortLinuxCUDATgzURL         = "https://github.com/microsoft/onnxruntime/releases/download/v1.23.2/onnxruntime-linux-x64-gpu-1.23.2.tgz"
	ortLinuxCUDATgzSHA256      = "2083e361072a79ce16a90dcd5f5cb3ab92574a82a3ce0ac01e5cfa3158176f53"
	ortLinuxMIGraphXWhlURL     = "https://repo.radeon.com/rocm/manylinux/rocm-rel-7.2.4/onnxruntime_migraphx-1.23.2-cp312-cp312-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl"
	ortLinuxMIGraphXWhlSHA256  = "ee8edeb2ba6a8d99b3043b23e812423e6f10333b508e003fc77b0feda197449f"
)

// Artifact is one pinned download. An empty SHA256 is a programming error.
// When ArchiveEntry is non-empty, URL points to a ZIP (.jar/.whl) or gzipped
// tar (.tgz) archive whose digest must match ArchiveSHA256 before ArchiveEntry
// is extracted and checked against SHA256.
type Artifact struct {
	Name          string
	URL           string
	SHA256        string
	ArchiveEntry  string
	ArchiveSHA256 string
}

// Artifacts returns the pinned runtime and model artifacts for the current host.
func Artifacts(model string) []Artifact {
	_, accel := detectAccel()
	return artifactsFor(runtime.GOOS, runtime.GOARCH, accel, model)
}

func artifactsFor(goos, goarch, accel, model string) []Artifact {
	if model == "" {
		return nil
	}
	spec, err := Lookup(model)
	if err != nil || spec.ID == "none" {
		return nil
	}
	rt, ok := runtimeArtifacts(goos, goarch, accel)
	if !ok {
		return nil
	}
	var modelArts []Artifact
	switch spec.ID {
	case "gemma2":
		modelArts = []Artifact{
			{
				Name:   "model_quantized.onnx",
				URL:    "https://huggingface.co/onnx-community/embeddinggemma-300m-ONNX/resolve/5090578d9565bb06545b4552f76e6bc2c93e4a66/onnx/model_quantized.onnx",
				SHA256: "172efde319fe1542dc41f31be6154910b05b78f7a861c265c4600eec906bd6d8",
			},
			{
				Name:   "model_quantized.onnx_data",
				URL:    "https://huggingface.co/onnx-community/embeddinggemma-300m-ONNX/resolve/5090578d9565bb06545b4552f76e6bc2c93e4a66/onnx/model_quantized.onnx_data",
				SHA256: "705626e28e4c23c82ade34566b4197d97f534c12275fa406dfb71e9937d388c0",
			},
			{
				Name:   "tokenizer.json",
				URL:    "https://huggingface.co/onnx-community/embeddinggemma-300m-ONNX/resolve/5090578d9565bb06545b4552f76e6bc2c93e4a66/tokenizer.json",
				SHA256: "4dda02faaf32bc91031dc8c88457ac272b00c1016cc679757d1c441b248b9c47",
			},
		}
	case "qwen3":
		modelArts = []Artifact{
			{
				Name:   "model_quantized.onnx",
				URL:    "https://huggingface.co/onnx-community/Qwen3-Embedding-0.6B-ONNX/resolve/c25a394dd583836952667c12f008335071b3f43d/onnx/model_quantized.onnx",
				SHA256: "87cd124e0ef1fd1f223ebc283efccbaeac386d0b08344701c46975d0657b591f",
			},
			{
				Name:   "tokenizer.json",
				URL:    "https://huggingface.co/onnx-community/Qwen3-Embedding-0.6B-ONNX/resolve/c25a394dd583836952667c12f008335071b3f43d/tokenizer.json",
				SHA256: "def76fb086971c7867b829c23a26261e38d9d74e02139253b38aeb9df8b4b50a",
			},
		}
	default:
		return nil
	}
	out := make([]Artifact, 0, len(rt)+len(modelArts))
	out = append(out, rt...)
	return append(out, modelArts...)
}

func runtimeArtifacts(goos, goarch, accel string) ([]Artifact, bool) {
	switch goos + "/" + goarch {
	case "darwin/arm64":
		return []Artifact{{
			Name:          "libonnxruntime.dylib",
			URL:           ortJarURL,
			ArchiveSHA256: ortJarSHA256,
			ArchiveEntry:  "ai/onnxruntime/native/osx-aarch64/libonnxruntime.dylib",
			SHA256:        "c3b657ab2e05fb17104e75d9f1a03f77440c999058a94852d82a513d8f731932",
		}}, true
	case "darwin/amd64":
		return []Artifact{{
			Name:          "libonnxruntime.dylib",
			URL:           ortJarURL,
			ArchiveSHA256: ortJarSHA256,
			ArchiveEntry:  "ai/onnxruntime/native/osx-x64/libonnxruntime.dylib",
			SHA256:        "004dfca29b6617b125b9415bc25c50b33a2d048d2c57c019b5356922bbc63b2a",
		}}, true
	case "linux/amd64":
		switch accel {
		case "CUDA":
			return []Artifact{
				{
					Name:          "libonnxruntime.so",
					URL:           ortLinuxCUDATgzURL,
					ArchiveSHA256: ortLinuxCUDATgzSHA256,
					ArchiveEntry:  "onnxruntime-linux-x64-gpu-1.23.2/lib/libonnxruntime.so.1.23.2",
					SHA256:        "dfca180cdcb0d79fb64a5a548da34cdea810d5145520f59c8b12201802966716",
				},
				{
					Name:          "libonnxruntime_providers_shared.so",
					URL:           ortLinuxCUDATgzURL,
					ArchiveSHA256: ortLinuxCUDATgzSHA256,
					ArchiveEntry:  "onnxruntime-linux-x64-gpu-1.23.2/lib/libonnxruntime_providers_shared.so",
					SHA256:        "ebbfc73b7da61d56eba58cb3eb76caa6dcba8b3026f1d75626bb580ffe3cb69b",
				},
				{
					Name:          "libonnxruntime_providers_cuda.so",
					URL:           ortLinuxCUDATgzURL,
					ArchiveSHA256: ortLinuxCUDATgzSHA256,
					ArchiveEntry:  "onnxruntime-linux-x64-gpu-1.23.2/lib/libonnxruntime_providers_cuda.so",
					SHA256:        "78760bb32dcebf7997c6b2300b1d3cbcf3aee8e297998bc4f76c7e1b84c116f1",
				},
			}, true
		case "ROCm", "MIGraphX":
			return []Artifact{
				{
					Name:          "libonnxruntime.so",
					URL:           ortLinuxMIGraphXWhlURL,
					ArchiveSHA256: ortLinuxMIGraphXWhlSHA256,
					ArchiveEntry:  "onnxruntime/capi/libonnxruntime.so.1.23.2",
					SHA256:        "d2e73362399ee31c4d31cc2c93f92e22efc8eafc1590c7c4643ada5b5ec944ff",
				},
				{
					Name:          "libonnxruntime_providers_shared.so",
					URL:           ortLinuxMIGraphXWhlURL,
					ArchiveSHA256: ortLinuxMIGraphXWhlSHA256,
					ArchiveEntry:  "onnxruntime/capi/libonnxruntime_providers_shared.so",
					SHA256:        "5e02c1ff90e7d71365264dbb6767c00f04a8b57a96cddbc0085c61fa1393250d",
				},
				{
					Name:          "libonnxruntime_providers_migraphx.so",
					URL:           ortLinuxMIGraphXWhlURL,
					ArchiveSHA256: ortLinuxMIGraphXWhlSHA256,
					ArchiveEntry:  "onnxruntime/capi/libonnxruntime_providers_migraphx.so",
					SHA256:        "f3fb0b10996b2a2f94afc59edf6fab421bfa12842f09518339d1e0d8f3bd86c7",
				},
			}, true
		default:
			return []Artifact{{
				Name:          "libonnxruntime.so",
				URL:           ortJarURL,
				ArchiveSHA256: ortJarSHA256,
				ArchiveEntry:  "ai/onnxruntime/native/linux-x64/libonnxruntime.so",
				SHA256:        "13ab8084954fa4a47c777880180b90810d6020f021441395712b48a75b74c68b",
			}}, true
		}
	case "linux/arm64":
		return []Artifact{{
			Name:          "libonnxruntime.so",
			URL:           ortJarURL,
			ArchiveSHA256: ortJarSHA256,
			ArchiveEntry:  "ai/onnxruntime/native/linux-aarch64/libonnxruntime.so",
			SHA256:        "648ffa64fbe027ae27139109410900cf776a030dec2dbbac51053318cc44c286",
		}}, true
	default:
		return nil, false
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
		if a.ArchiveEntry != "" && a.ArchiveSHA256 == "" {
			return false
		}
	}
	return true
}
