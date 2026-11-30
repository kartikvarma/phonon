# Task: Model tokenization, ONNX Run, and pooling

- **id:** t28
- **slice:** ort-session
- **status:** proposed

## Acceptance criteria

- [ ] `openModelTokenizer` wraps `tokens.Open` for `tokenizer.json`, parses `post_processor` (`TemplateProcessing` directly or inside `Sequence`) for `bosIDs` and `eosIDs`, resolves `padID` from `added_tokens` (`<pad>` then `<|endoftext|>`), and truncates raw tokens to preserve BOS/EOS within `maxTokens`.
- [ ] `encodeBatch` builds right-padded `int64[B, T]` `input_ids`, `attention_mask`, and boolean masks per sequence (`T >= 1`).
- [ ] `ortSessionBackend.Embed` constructs `OrtValue` input tensors for discovered session inputs (`input_ids`, `attention_mask`, `token_type_ids`, `position_ids`, and 0-length `past_key_values.*` KV cache tensors), calls `OrtApi.Run`, reads `float32` output tensor data (3D `last_hidden_state` or 2D `sentence_embedding`), and runs `ModelSpec.Pool` for Matryoshka truncation and L2 normalization.
- [ ] All input/output `OrtValue` and `OrtTensorTypeAndShapeInfo` handles are released after every `Run` call, and empty batch / cancelled context / closed backend cases behave cleanly.
- [ ] `TestDaemonEmbedRealORT` verifies `daemon.New` + `Build` with real `embed.OpenBackend` (backed by compiled `fake_ort.c`) writes valid vectors to `vectors.bin`.

## Interfaces this task owns

- `modelTokenizer`, `openModelTokenizer`, `encodeBatch` in `internal/embed/tokenize.go`
- `ortSessionBackend.Embed` in `internal/embed/ort.go`

## Files

- Create: `internal/embed/tokenize.go`
- Create: `internal/embed/tokenize_test.go`
- Modify: `internal/embed/ort.go`, `internal/embed/ort_test.go`, `internal/embed/backend.go`, `internal/embed/backend_test.go`
- Create: `internal/daemon/embed_ort_test.go` (`//go:build !noembed`)

## Test plan

- `go test -v -race -tags notreesitter ./internal/embed`
- `go test -v -race -tags notreesitter -run TestDaemonEmbedRealORT ./internal/daemon`
- `go test -tags "noembed notreesitter" ./internal/embed ./internal/daemon`

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

Obsolete `runtimeBackend` placeholder in `backend.go` is removed in favor of `ortSessionBackend`.
