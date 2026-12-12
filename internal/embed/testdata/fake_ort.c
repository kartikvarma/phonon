#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
    int32_t code;
    char* msg;
} FakeStatus;

typedef struct {
    int dummy;
} FakeEnv;

typedef struct {
    char last_ep[64];
} FakeSessionOptions;

typedef struct {
    int dummy;
} FakeMemoryInfo;

typedef struct {
    int dummy;
} FakeAllocator;

typedef struct {
    int32_t elem_type;
    size_t dims_count;
    int64_t dims[8];
} FakeTensorInfo;

typedef struct {
    FakeTensorInfo tensor;
} FakeTypeInfo;

typedef struct {
    int32_t elem_type;
    size_t dims_count;
    int64_t dims[8];
    void* data;
    size_t data_len;
    int owns_data;
} FakeValue;

typedef struct {
    int mode; // 0 = 3d, 1 = 2d, 2 = qwen3_kv
    int dims;
    char fail_ep[256];
    char fail_append[256];
    char leak_log[512];
} FakeSession;

typedef struct {
    void* (*GetApi)(uint32_t version);
    const char* (*GetVersionString)(void);
} FakeApiBase;

static int g_env_count = 0;
static int g_opts_count = 0;
static int g_sess_count = 0;
static int g_mem_count = 0;
static int g_val_count = 0;
static int g_type_count = 0;
static int g_shape_count = 0;
static int g_alloc_count = 0;
static char g_leak_log[512] = "";
static FakeAllocator g_default_alloc = {0};

static FakeStatus* make_status(int32_t code, const char* msg) {
    FakeStatus* st = (FakeStatus*)calloc(1, sizeof(FakeStatus));
    st->code = code;
    st->msg = strdup(msg ? msg : "error");
    return st;
}

static int csv_contains(const char* csv, const char* needle) {
    if (!csv || !csv[0] || !needle || !needle[0]) return 0;
    const char* p = csv;
    size_t nlen = strlen(needle);
    while (*p) {
        const char* comma = strchr(p, ',');
        size_t len = comma ? (size_t)(comma - p) : strlen(p);
        if (len == nlen && strncmp(p, needle, len) == 0) {
            return 1;
        }
        if (!comma) break;
        p = comma + 1;
    }
    return 0;
}

static int32_t fake_GetErrorCode(const FakeStatus* st) {
    return st ? st->code : 0;
}

static const char* fake_GetErrorMessage(const FakeStatus* st) {
    return st && st->msg ? st->msg : "";
}

static void fake_ReleaseStatus(FakeStatus* st) {
    if (!st) return;
    free(st->msg);
    free(st);
}

static FakeStatus* fake_CreateEnv(int32_t level, const char* logid, FakeEnv** out) {
    (void)level;
    (void)logid;
    g_env_count++;
    *out = (FakeEnv*)calloc(1, sizeof(FakeEnv));
    return NULL;
}

static void fake_ReleaseEnv(FakeEnv* env) {
    if (!env) return;
    free(env);
    g_env_count--;
    if (g_leak_log[0]) {
        FILE* f = fopen(g_leak_log, "w");
        if (f) {
            fprintf(f, "env=%d opts=%d sess=%d mem=%d val=%d type=%d shape=%d alloc=%d\n",
                    g_env_count, g_opts_count, g_sess_count, g_mem_count,
                    g_val_count, g_type_count, g_shape_count, g_alloc_count);
            fclose(f);
        }
        g_leak_log[0] = '\0';
    }
}

static FakeStatus* fake_CreateSessionOptions(FakeSessionOptions** out) {
    g_opts_count++;
    FakeSessionOptions* opts = (FakeSessionOptions*)calloc(1, sizeof(FakeSessionOptions));
    strcpy(opts->last_ep, "CPU");
    *out = opts;
    return NULL;
}

static void fake_ReleaseSessionOptions(FakeSessionOptions* opts) {
    if (!opts) return;
    free(opts);
    g_opts_count--;
}

static FakeStatus* fake_SetSessionGraphOptimizationLevel(FakeSessionOptions* opts, int32_t level) {
    (void)opts;
    (void)level;
    return NULL;
}

static FakeStatus* fake_SetIntraOpNumThreads(FakeSessionOptions* opts, int32_t threads) {
    (void)opts;
    (void)threads;
    return NULL;
}

static FakeStatus* fake_AppendExecutionProvider(FakeSessionOptions* opts, const char* name, const char* const* keys, const char* const* vals, size_t n) {
    (void)keys;
    (void)vals;
    (void)n;
    if (!opts || !name) return make_status(1, "invalid provider");
    snprintf(opts->last_ep, sizeof(opts->last_ep), "%s", name);
    return NULL;
}

static FakeStatus* fake_CreateCUDAProviderOptions(void** out) {
    *out = calloc(1, 8);
    return NULL;
}

static void fake_ReleaseCUDAProviderOptions(void* p) {
    free(p);
}

static FakeStatus* fake_AppendCUDA(FakeSessionOptions* opts, void* cuda_opts) {
    (void)cuda_opts;
    snprintf(opts->last_ep, sizeof(opts->last_ep), "%s", "CUDA");
    return NULL;
}

static FakeStatus* fake_CreateROCMProviderOptions(void** out) {
    *out = calloc(1, 8);
    return NULL;
}

static void fake_ReleaseROCMProviderOptions(void* p) {
    free(p);
}

typedef struct {
    int device_id;
    int migraphx_fp16_enable;
    int migraphx_fp8_enable;
    int migraphx_int8_enable;
    int migraphx_use_native_calibration_table;
    const char* migraphx_int8_calibration_table_name;
    int migraphx_save_compiled_model;
    const char* migraphx_save_model_path;
    int migraphx_load_compiled_model;
    const char* migraphx_load_model_path;
    bool migraphx_exhaustive_tune;
    size_t migraphx_mem_limit;
    int migraphx_arena_extend_strategy;
} FakeMIGraphXProviderOptions;

static FakeStatus* fake_AppendMIGraphX(FakeSessionOptions* opts, const FakeMIGraphXProviderOptions* mig_opts) {
    if (!opts || !mig_opts) {
        return make_status(1, "invalid MIGraphX options");
    }
    if (mig_opts->migraphx_mem_limit != SIZE_MAX) {
        return make_status(1, "unexpected migraphx_mem_limit");
    }
    snprintf(opts->last_ep, sizeof(opts->last_ep), "%s", "MIGraphX");
    return NULL;
}

static FakeStatus* fake_AppendROCM(FakeSessionOptions* opts, void* rocm_opts) {
    (void)rocm_opts;
    snprintf(opts->last_ep, sizeof(opts->last_ep), "%s", "ROCm");
    return NULL;
}

static void parse_model_file(const char* path, FakeSession* sess) {
    sess->mode = 0;
    sess->dims = 768;
    FILE* f = fopen(path, "r");
    if (!f) return;
    char line[1024];
    while (fgets(line, sizeof(line), f)) {
        size_t len = strlen(line);
        while (len > 0 && (line[len-1] == '\n' || line[len-1] == '\r')) {
            line[--len] = '\0';
        }
        if (strncmp(line, "mode=", 5) == 0) {
            if (strcmp(line + 5, "2d") == 0) sess->mode = 1;
            else if (strcmp(line + 5, "qwen3_kv") == 0) {
                sess->mode = 2;
                if (sess->dims == 768) sess->dims = 1024;
            }
        } else if (strncmp(line, "dims=", 5) == 0) {
            sess->dims = atoi(line + 5);
        } else if (strncmp(line, "fail_ep=", 8) == 0) {
            snprintf(sess->fail_ep, sizeof(sess->fail_ep), "%s", line + 8);
        } else if (strncmp(line, "leak_log=", 9) == 0) {
            snprintf(sess->leak_log, sizeof(sess->leak_log), "%s", line + 9);
            snprintf(g_leak_log, sizeof(g_leak_log), "%s", line + 9);
        }
    }
    fclose(f);
}

static FakeStatus* fake_CreateSession(const FakeEnv* env, const char* model_path, const FakeSessionOptions* opts, FakeSession** out) {
    (void)env;
    FakeSession* sess = (FakeSession*)calloc(1, sizeof(FakeSession));
    parse_model_file(model_path, sess);
    if (opts && csv_contains(sess->fail_ep, opts->last_ep)) {
        char msg[128];
        snprintf(msg, sizeof(msg), "provider %s unavailable", opts->last_ep);
        free(sess);
        return make_status(1, msg);
    }
    g_sess_count++;
    *out = sess;
    return NULL;
}

static void fake_ReleaseSession(FakeSession* sess) {
    if (!sess) return;
    free(sess);
    g_sess_count--;
}

static FakeStatus* fake_SessionGetInputCount(const FakeSession* sess, size_t* out) {
    *out = (sess->mode == 2) ? 5 : 2;
    return NULL;
}

static FakeStatus* fake_SessionGetOutputCount(const FakeSession* sess, size_t* out) {
    *out = (sess->mode == 1) ? 2 : 1;
    return NULL;
}

static FakeStatus* fake_SessionGetInputName(const FakeSession* sess, size_t idx, FakeAllocator* alloc, char** out) {
    (void)alloc;
    const char* name = "";
    if (sess->mode == 2) {
        const char* names[5] = {"input_ids", "attention_mask", "position_ids", "past_key_values.0.key", "past_key_values.0.value"};
        name = (idx < 5) ? names[idx] : "";
    } else {
        const char* names[2] = {"input_ids", "attention_mask"};
        name = (idx < 2) ? names[idx] : "";
    }
    g_alloc_count++;
    *out = strdup(name);
    return NULL;
}

static FakeStatus* fake_SessionGetOutputName(const FakeSession* sess, size_t idx, FakeAllocator* alloc, char** out) {
    (void)alloc;
    const char* name = "last_hidden_state";
    if (sess->mode == 1 && idx == 1) {
        name = "sentence_embedding";
    }
    g_alloc_count++;
    *out = strdup(name);
    return NULL;
}

static FakeStatus* fake_SessionGetInputTypeInfo(const FakeSession* sess, size_t idx, FakeTypeInfo** out) {
    FakeTypeInfo* ti = (FakeTypeInfo*)calloc(1, sizeof(FakeTypeInfo));
    g_type_count++;
    if (sess->mode == 2 && idx >= 3) {
        ti->tensor.elem_type = 1; // float
        ti->tensor.dims_count = 4;
        ti->tensor.dims[0] = -1;
        ti->tensor.dims[1] = 8;
        ti->tensor.dims[2] = -1;
        ti->tensor.dims[3] = 128;
    } else {
        ti->tensor.elem_type = 7; // int64
        ti->tensor.dims_count = 2;
        ti->tensor.dims[0] = -1;
        ti->tensor.dims[1] = -1;
    }
    *out = ti;
    return NULL;
}

static FakeStatus* fake_SessionGetOutputTypeInfo(const FakeSession* sess, size_t idx, FakeTypeInfo** out) {
    FakeTypeInfo* ti = (FakeTypeInfo*)calloc(1, sizeof(FakeTypeInfo));
    g_type_count++;
    ti->tensor.elem_type = 1; // float
    if (sess->mode == 1 && idx == 1) {
        ti->tensor.dims_count = 2;
        ti->tensor.dims[0] = -1;
        ti->tensor.dims[1] = sess->dims;
    } else {
        ti->tensor.dims_count = 3;
        ti->tensor.dims[0] = -1;
        ti->tensor.dims[1] = -1;
        ti->tensor.dims[2] = sess->dims;
    }
    *out = ti;
    return NULL;
}

static void fake_ReleaseTypeInfo(FakeTypeInfo* ti) {
    if (!ti) return;
    free(ti);
    g_type_count--;
}

static FakeStatus* fake_CastTypeInfoToTensorInfo(const FakeTypeInfo* ti, const FakeTensorInfo** out) {
    *out = ti ? &ti->tensor : NULL;
    return NULL;
}

static FakeStatus* fake_GetTensorElementType(const FakeTensorInfo* info, int32_t* out) {
    *out = info->elem_type;
    return NULL;
}

static FakeStatus* fake_GetDimensionsCount(const FakeTensorInfo* info, size_t* out) {
    *out = info->dims_count;
    return NULL;
}

static FakeStatus* fake_GetDimensions(const FakeTensorInfo* info, int64_t* dims, size_t len) {
    for (size_t i = 0; i < len && i < info->dims_count; i++) {
        dims[i] = info->dims[i];
    }
    return NULL;
}

static FakeStatus* fake_GetTensorShapeElementCount(const FakeTensorInfo* info, size_t* out) {
    size_t total = 1;
    for (size_t i = 0; i < info->dims_count; i++) {
        total *= (size_t)info->dims[i];
    }
    *out = total;
    return NULL;
}

static FakeStatus* fake_GetTensorTypeAndShape(const FakeValue* v, FakeTensorInfo** out) {
    FakeTensorInfo* info = (FakeTensorInfo*)calloc(1, sizeof(FakeTensorInfo));
    g_shape_count++;
    info->elem_type = v->elem_type;
    info->dims_count = v->dims_count;
    for (size_t i = 0; i < v->dims_count && i < 8; i++) {
        info->dims[i] = v->dims[i];
    }
    *out = info;
    return NULL;
}

static void fake_ReleaseTensorTypeAndShapeInfo(FakeTensorInfo* info) {
    if (!info) return;
    free(info);
    g_shape_count--;
}

static FakeStatus* fake_GetAllocatorWithDefaultOptions(FakeAllocator** out) {
    *out = &g_default_alloc;
    return NULL;
}

static FakeStatus* fake_AllocatorFree(FakeAllocator* alloc, void* p) {
    (void)alloc;
    if (p) {
        free(p);
        g_alloc_count--;
    }
    return NULL;
}

static FakeStatus* fake_CreateCpuMemoryInfo(int32_t alloc_type, int32_t mem_type, FakeMemoryInfo** out) {
    (void)alloc_type;
    (void)mem_type;
    g_mem_count++;
    *out = (FakeMemoryInfo*)calloc(1, sizeof(FakeMemoryInfo));
    return NULL;
}

static void fake_ReleaseMemoryInfo(FakeMemoryInfo* mi) {
    if (!mi) return;
    free(mi);
    g_mem_count--;
}

static FakeStatus* fake_CreateTensorWithDataAsOrtValue(const FakeMemoryInfo* mi, void* data, size_t data_len,
                                                      const int64_t* shape, size_t shape_len, int32_t elem_type, FakeValue** out) {
    (void)mi;
    FakeValue* v = (FakeValue*)calloc(1, sizeof(FakeValue));
    g_val_count++;
    v->elem_type = elem_type;
    v->dims_count = shape_len;
    for (size_t i = 0; i < shape_len && i < 8; i++) {
        v->dims[i] = shape[i];
    }
    v->data = data;
    v->data_len = data_len;
    v->owns_data = 0;
    *out = v;
    return NULL;
}

static FakeStatus* fake_GetTensorMutableData(FakeValue* v, void** out) {
    *out = v->data;
    return NULL;
}

static void fake_ReleaseValue(FakeValue* v) {
    if (!v) return;
    if (v->owns_data && v->data) {
        free(v->data);
    }
    free(v);
    g_val_count--;
}

static FakeStatus* fake_Run(FakeSession* sess, const void* run_opts,
                            const char* const* in_names, const FakeValue* const* inputs, size_t in_len,
                            const char* const* out_names, size_t out_len, FakeValue** outputs) {
    (void)run_opts;
    if (in_len < 2 || out_len != 1) {
        return make_status(1, "bad io count");
    }
    const FakeValue* ids_val = NULL;
    const FakeValue* mask_val = NULL;
    const FakeValue* pos_val = NULL;
    for (size_t i = 0; i < in_len; i++) {
        if (strcmp(in_names[i], "input_ids") == 0) ids_val = inputs[i];
        else if (strcmp(in_names[i], "attention_mask") == 0) mask_val = inputs[i];
        else if (strcmp(in_names[i], "position_ids") == 0) pos_val = inputs[i];
        else if (strncmp(in_names[i], "past_key_values.", 16) == 0) {
            if (inputs[i]->dims_count != 4 || inputs[i]->dims[2] != 0 || inputs[i]->data_len != 0) {
                return make_status(1, "bad kv cache shape");
            }
        }
    }
    if (!ids_val || !mask_val || ids_val->dims_count != 2 || mask_val->dims_count != 2) {
        return make_status(1, "missing input_ids or attention_mask");
    }
    int64_t B = ids_val->dims[0];
    int64_t T = ids_val->dims[1];
    if (mask_val->dims[0] != B || mask_val->dims[1] != T) {
        return make_status(1, "mask shape mismatch");
    }
    const int64_t* ids = (const int64_t*)ids_val->data;
    const int64_t* mask = (const int64_t*)mask_val->data;
    if (sess->mode == 2) {
        if (!pos_val || pos_val->dims_count != 2 || pos_val->dims[0] != B || pos_val->dims[1] != T) {
            return make_status(1, "missing position_ids");
        }
        const int64_t* pos = (const int64_t*)pos_val->data;
        for (int64_t b = 0; b < B; b++) {
            for (int64_t t = 0; t < T; t++) {
                if (pos[b * T + t] != t) {
                    return make_status(1, "bad position_ids");
                }
            }
        }
    }

    int D = sess->dims;
    FakeValue* out = (FakeValue*)calloc(1, sizeof(FakeValue));
    g_val_count++;
    out->elem_type = 1; // float
    out->owns_data = 1;

    if (sess->mode == 1 && strcmp(out_names[0], "sentence_embedding") == 0) {
        out->dims_count = 2;
        out->dims[0] = B;
        out->dims[1] = D;
        float* buf = (float*)calloc((size_t)(B * D), sizeof(float));
        for (int64_t b = 0; b < B; b++) {
            int64_t acc = 0;
            for (int64_t t = 0; t < T; t++) {
                if (mask[b * T + t] != 0) {
                    acc += ids[b * T + t] + 1;
                }
            }
            for (int d = 0; d < D; d++) {
                buf[b * D + d] = (float)(acc + d + 1);
            }
        }
        out->data = buf;
        out->data_len = (size_t)(B * D) * sizeof(float);
        outputs[0] = out;
        return NULL;
    }

    out->dims_count = 3;
    out->dims[0] = B;
    out->dims[1] = T;
    out->dims[2] = D;
    float* buf = (float*)calloc((size_t)(B * T * D), sizeof(float));
    for (int64_t b = 0; b < B; b++) {
        for (int64_t t = 0; t < T; t++) {
            int64_t idx = b * T + t;
            float* row = buf + idx * D;
            if (mask[idx] == 0) {
                for (int d = 0; d < D; d++) {
                    row[d] = 9999.0f;
                }
            } else if (sess->mode == 2) {
                row[0] = (float)(ids[idx] + 1);
                for (int d = 1; d < D; d++) {
                    row[d] = (float)(t + 1) * ((float)(d + 1) / (float)D);
                }
            } else {
                float tok = (float)(ids[idx] + 1);
                for (int d = 0; d < D; d++) {
                    float bump = ((d % 7) == (int)(ids[idx] % 7)) ? 3.0f : 0.0f;
                    row[d] = (tok + bump) * ((float)(d + 1) / (float)D);
                }
            }
        }
    }
    out->data = buf;
    out->data_len = (size_t)(B * T * D) * sizeof(float);
    outputs[0] = out;
    return NULL;
}

static void* g_ort_api[260] = {0};

static void init_table(void) {
    if (g_ort_api[1]) return;
    g_ort_api[1] = (void*)fake_GetErrorCode;
    g_ort_api[2] = (void*)fake_GetErrorMessage;
    g_ort_api[3] = (void*)fake_CreateEnv;
    g_ort_api[7] = (void*)fake_CreateSession;
    g_ort_api[9] = (void*)fake_Run;
    g_ort_api[10] = (void*)fake_CreateSessionOptions;
    g_ort_api[23] = (void*)fake_SetSessionGraphOptimizationLevel;
    g_ort_api[24] = (void*)fake_SetIntraOpNumThreads;
    g_ort_api[30] = (void*)fake_SessionGetInputCount;
    g_ort_api[31] = (void*)fake_SessionGetOutputCount;
    g_ort_api[33] = (void*)fake_SessionGetInputTypeInfo;
    g_ort_api[34] = (void*)fake_SessionGetOutputTypeInfo;
    g_ort_api[36] = (void*)fake_SessionGetInputName;
    g_ort_api[37] = (void*)fake_SessionGetOutputName;
    g_ort_api[49] = (void*)fake_CreateTensorWithDataAsOrtValue;
    g_ort_api[51] = (void*)fake_GetTensorMutableData;
    g_ort_api[55] = (void*)fake_CastTypeInfoToTensorInfo;
    g_ort_api[60] = (void*)fake_GetTensorElementType;
    g_ort_api[61] = (void*)fake_GetDimensionsCount;
    g_ort_api[62] = (void*)fake_GetDimensions;
    g_ort_api[64] = (void*)fake_GetTensorShapeElementCount;
    g_ort_api[65] = (void*)fake_GetTensorTypeAndShape;
    g_ort_api[69] = (void*)fake_CreateCpuMemoryInfo;
    g_ort_api[76] = (void*)fake_AllocatorFree;
    g_ort_api[78] = (void*)fake_GetAllocatorWithDefaultOptions;
    g_ort_api[92] = (void*)fake_ReleaseEnv;
    g_ort_api[93] = (void*)fake_ReleaseStatus;
    g_ort_api[94] = (void*)fake_ReleaseMemoryInfo;
    g_ort_api[95] = (void*)fake_ReleaseSession;
    g_ort_api[96] = (void*)fake_ReleaseValue;
    g_ort_api[98] = (void*)fake_ReleaseTypeInfo;
    g_ort_api[99] = (void*)fake_ReleaseTensorTypeAndShapeInfo;
    g_ort_api[100] = (void*)fake_ReleaseSessionOptions;
    g_ort_api[153] = (void*)fake_AppendROCM;
    g_ort_api[204] = (void*)fake_AppendCUDA;
    g_ort_api[205] = (void*)fake_CreateCUDAProviderOptions;
    g_ort_api[208] = (void*)fake_ReleaseCUDAProviderOptions;
    g_ort_api[209] = (void*)fake_AppendMIGraphX;
    g_ort_api[216] = (void*)fake_AppendExecutionProvider;
    g_ort_api[255] = (void*)fake_CreateROCMProviderOptions;
    g_ort_api[258] = (void*)fake_ReleaseROCMProviderOptions;
}

static void* fake_GetApi(uint32_t version) {
    if (version < 12 || version > 30) return NULL;
    init_table();
    return (void*)g_ort_api;
}

static const char* fake_GetVersionString(void) {
    return "1.23.2";
}

static FakeApiBase g_api_base = {
    fake_GetApi,
    fake_GetVersionString,
};

const FakeApiBase* OrtGetApiBase(void) {
    return &g_api_base;
}
