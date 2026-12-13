package embed

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "phonon-embed-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("PHONON_CONFIG_DIR", filepath.Join(dir, "config"))
	os.Setenv("PHONON_CACHE_DIR", filepath.Join(dir, "cache"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestOfferTextAndChoose(t *testing.T) {
	big := Hardware{RAMGB: 16, Accel: true, AccelName: "CoreML"}
	offer := OfferText(big)
	for _, line := range []string{
		"1) gemma2 (default)",
		"2) qwen3 (recommended on this hardware for higher code accuracy)",
		"3) none",
	} {
		if !strings.Contains(offer, line) {
			t.Fatalf("offer missing %q:\n%s", line, offer)
		}
	}
	if strings.Contains(offer, "not recommended") {
		t.Fatalf("16GB accel should recommend qwen3:\n%s", offer)
	}

	small := Hardware{RAMGB: 8, Accel: false}
	offer = OfferText(small)
	if !strings.Contains(offer, "2) qwen3 (not recommended for this hardware)") {
		t.Fatalf("8GB should not recommend qwen3:\n%s", offer)
	}
	if strings.Contains(offer, "recommended on this hardware") {
		t.Fatalf("8GB marked recommended:\n%s", offer)
	}

	for _, tc := range []struct{ in, want string }{
		{"\n", "gemma2"},
		{"1\n", "gemma2"},
		{"gemma2\n", "gemma2"},
		{"2\n", "qwen3"},
		{"qwen3\n", "qwen3"},
		{"3\n", "none"},
		{"none\n", "none"},
	} {
		got, err := Choose(big, "", strings.NewReader(tc.in))
		if err != nil || got != tc.want {
			t.Fatalf("Choose %q = %q, %v", tc.in, got, err)
		}
	}
	if _, err := Choose(small, "", strings.NewReader("later\n")); err == nil {
		t.Fatal("expected error")
	}
	got, err := Choose(small, "none", errReader{})
	if err != nil || got != "none" {
		t.Fatalf("flag choice = %q, %v", got, err)
	}
}

func TestPrefetchDigest(t *testing.T) {
	dir := t.TempDir()
	tok := []byte("tokenizer-bytes")
	lib := []byte("runtime-bytes")
	var hits int
	var sawLock, sawProgress bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		lock, err := os.ReadFile(filepath.Join(dir, "models", "gemma2.lock"))
		if err == nil && strings.TrimSpace(string(lock)) == strconv.Itoa(os.Getpid()) {
			sawLock = true
		}
		if b, err := os.ReadFile(filepath.Join(dir, "models", "gemma2.progress")); err == nil && strings.TrimSpace(string(b)) != "" {
			sawProgress = true
		}
		switch r.URL.Path {
		case "/tok":
			w.Write(tok)
		case "/lib":
			w.Write(lib)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sum := func(b []byte) string {
		d := sha256.Sum256(b)
		return hex.EncodeToString(d[:])
	}
	arts := []Artifact{
		{Name: "tokenizer.json", URL: srv.URL + "/tok", SHA256: sum(tok)},
		{Name: "libonnxruntime.dylib", URL: srv.URL + "/lib", SHA256: sum(lib)},
	}
	if err := Prefetch(context.Background(), "gemma2", dir, arts, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if hits != 2 || !sawLock || !sawProgress {
		t.Fatalf("hits %d lock %v progress %v", hits, sawLock, sawProgress)
	}
	if err := Prefetch(context.Background(), "gemma2", dir, arts, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if hits != 2 {
		t.Fatalf("cache hit downloaded, hits %d", hits)
	}
	if _, err := os.Stat(filepath.Join(dir, "models", "gemma2.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock still present: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "models", "gemma2", "tokenizer.json"))
	if err != nil || string(got) != string(tok) {
		t.Fatalf("tokenizer %q %v", got, err)
	}
	got, err = os.ReadFile(filepath.Join(dir, "runtime", ortVersion, "libonnxruntime.dylib"))
	if err != nil || string(got) != string(lib) {
		t.Fatalf("runtime %q %v", got, err)
	}
	pidTmp := filepath.Join(dir, "models", "gemma2", "tokenizer.json.tmp."+strconv.Itoa(os.Getpid()))
	if _, err := os.Stat(pidTmp); !os.IsNotExist(err) {
		t.Fatalf("tmp left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "models", "gemma2", "tokenizer.json.tmp")); !os.IsNotExist(err) {
		t.Fatalf("shared tmp left behind: %v", err)
	}
	prog, err := os.ReadFile(filepath.Join(dir, "models", "gemma2.progress"))
	if err != nil || strings.TrimSpace(string(prog)) != "100" {
		t.Fatalf("progress %q %v", prog, err)
	}

	badHits := hits
	err = Prefetch(context.Background(), "gemma2", dir, []Artifact{{
		Name: "tokenizer.json", URL: srv.URL + "/tok", SHA256: strings.Repeat("ab", 32),
	}}, srv.Client())
	if err == nil {
		t.Fatal("expected digest error")
	}
	if hits != badHits+1 {
		t.Fatalf("hits %d, want one more request", hits)
	}
	if _, statErr := os.Stat(pidTmp); !os.IsNotExist(statErr) {
		t.Fatalf("bad digest left tmp: %v", statErr)
	}
	got, err = os.ReadFile(filepath.Join(dir, "models", "gemma2", "tokenizer.json"))
	if err != nil || string(got) != string(tok) {
		t.Fatalf("good file changed %q %v", got, err)
	}

	before := hits
	err = Prefetch(context.Background(), "gemma2", dir, nil, srv.Client())
	if err == nil || hits != before {
		t.Fatalf("empty list err %v hits %d", err, hits)
	}
	err = Prefetch(context.Background(), "gemma2", dir, []Artifact{{
		Name: "tokenizer.json", URL: srv.URL + "/tok", SHA256: "",
	}}, srv.Client())
	if err == nil || hits != before {
		t.Fatalf("empty sha err %v hits %d", err, hits)
	}
}

func TestPrefetchSecondDoesNotDownload(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("tokenizer-bytes")
	sum := sha256.Sum256(payload)
	var hits int
	hold := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	defer letGo()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			close(hold)
			<-release
		}
		w.Write(payload)
	}))
	defer srv.Close()
	art := []Artifact{{Name: "tokenizer.json", URL: srv.URL, SHA256: hex.EncodeToString(sum[:])}}
	errCh := make(chan error, 1)
	go func() {
		errCh <- Prefetch(context.Background(), "gemma2", dir, art, srv.Client())
	}()
	select {
	case <-hold:
	case <-time.After(2 * time.Second):
		t.Fatal("first prefetch did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := Prefetch(ctx, "gemma2", dir, art, srv.Client()); err == nil {
		t.Fatal("second prefetch downloaded")
	}
	if hits != 1 {
		t.Fatalf("hits %d", hits)
	}
	lock := filepath.Join(dir, "models", "gemma2.lock")
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("lock removed while held: %v", err)
	}
	letGo()
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("owner left lock: %v", err)
	}

	// A dead PID does not block a later prefetch.
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte("999999999"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := hits
	if err := Prefetch(context.Background(), "gemma2", dir, art, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if hits != before {
		t.Fatalf("dead lock redownloaded, hits %d want %d", hits, before)
	}

	if err := os.Remove(filepath.Join(dir, "models", "gemma2", "tokenizer.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	before = hits
	if err := Prefetch(context.Background(), "gemma2", dir, art, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if hits != before+1 {
		t.Fatalf("empty lock hits %d, want %d", hits, before+1)
	}
}

func TestPrefetchPrivateTempFileHash(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("file-bytes")
	sum := sha256.Sum256(payload)
	pid := strconv.Itoa(os.Getpid())
	tmp := filepath.Join(dir, "models", "gemma2", "tokenizer.json.tmp."+pid)
	saw := false
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Header:        make(http.Header),
			ContentLength: int64(len(payload)),
			Body: io.NopCloser(&checkReader{r: bytes.NewReader(payload), fn: func() {
				if _, err := os.Stat(tmp); err != nil {
					t.Errorf("private temp: %v", err)
					return
				}
				saw = true
			}}),
		}, nil
	})}
	art := []Artifact{{Name: "tokenizer.json", URL: "http://prefetch.invalid/tok", SHA256: hex.EncodeToString(sum[:])}}
	if err := Prefetch(context.Background(), "gemma2", dir, art, client); err != nil || !saw {
		t.Fatalf("err %v saw %v", err, saw)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("temp remains: %v", err)
	}
	bad := art
	bad[0].SHA256 = strings.Repeat("ab", 32)
	if err := Prefetch(context.Background(), "gemma2", dir, bad, client); err == nil {
		t.Fatal("expected digest error")
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("bad digest left %s: %v", tmp, err)
	}
}

type checkReader struct {
	r  io.Reader
	fn func()
}

func (c *checkReader) Read(p []byte) (int, error) {
	if c.fn != nil {
		c.fn()
		c.fn = nil
	}
	return c.r.Read(p)
}

func TestConfigAndProbe(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", root)
	t.Setenv("PHONON_MODEL", "")

	if err := SaveConfig(Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig()
	if err != nil || cfg.Model != "gemma2" || cfg.Dims != 256 || cfg.Accelerator != "auto" {
		t.Fatalf("%+v %v", cfg, err)
	}
	t.Setenv("PHONON_MODEL", "qwen3")
	cfg, err = LoadConfig()
	if err != nil || cfg.Model != "qwen3" || cfg.Dims != 256 {
		t.Fatalf("override %+v %v", cfg, err)
	}

	mem := filepath.Join(t.TempDir(), "meminfo")
	oldMem := meminfoPath
	meminfoPath = mem
	t.Cleanup(func() { meminfoPath = oldMem })
	for _, tc := range []struct {
		kb   string
		want int
	}{
		{"16384000", 16},
		{"8388608", 8},
	} {
		body := "MemTotal:       " + tc.kb + " kB\n"
		if err := os.WriteFile(mem, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if h := Probe(); h.RAMGB != tc.want {
			t.Fatalf("MemTotal %s kB = %d GiB, want %d", tc.kb, h.RAMGB, tc.want)
		}
	}
}

func TestSpawnPrefetchDetaches(t *testing.T) {
	var got *exec.Cmd
	old := startPrefetch
	startPrefetch = func(cmd *exec.Cmd) error {
		got = cmd
		return nil
	}
	t.Cleanup(func() { startPrefetch = old })
	if err := SpawnPrefetch("/bin/phonon", "gemma2"); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Path != "/bin/phonon" {
		t.Fatalf("%+v", got)
	}
	if len(got.Args) != 4 || got.Args[1] != "prefetch" || got.Args[2] != "--model" || got.Args[3] != "gemma2" {
		t.Fatalf("args %v", got.Args)
	}
	if got.SysProcAttr == nil || !got.SysProcAttr.Setsid {
		t.Fatal("Setsid not set")
	}
	if got.Stdout == nil || got.Stderr == nil {
		t.Fatal("prefetch log not attached")
	}
}

func TestDownloadStatusNoHTTP(t *testing.T) {
	dir := t.TempDir()
	hits := 0
	old := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		hits++
		return nil, errString("unexpected http")
	})
	t.Cleanup(func() { http.DefaultTransport = old })

	models := filepath.Join(dir, "models")
	if err := os.MkdirAll(models, 0o755); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(models, "gemma2.lock")
	prog := filepath.Join(models, "gemma2.progress")
	release, err := HoldLock(dir, "gemma2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := HoldLock(dir, "gemma2"); err == nil {
		t.Fatal("second hold acquired the lock")
	}
	if err := os.WriteFile(prog, []byte("40\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	active, pct := DownloadStatus(dir, "gemma2")
	active2, pct2 := DownloadStatus(dir, "gemma2")
	if !active || !active2 || pct != 40 || pct2 != 40 || hits != 0 {
		t.Fatalf("active %v %v pct %d %d hits %d", active, active2, pct, pct2, hits)
	}
	for _, model := range []string{".", "/", ".."} {
		if a, p := DownloadStatus(dir, model); a || p != 0 {
			t.Fatalf("model %q active %v pct %d", model, a, p)
		}
	}
	release()

	if err := os.WriteFile(lock, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	active, pct = DownloadStatus(dir, "gemma2")
	if active || pct != 0 || hits != 0 {
		t.Fatalf("unlocked pid active %v pct %d hits %d", active, pct, hits)
	}
}

func TestLockHeldAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	release, err := HoldLock(dir, "gemma2")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHeldChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "PHONON_LOCK_CHILD=1", "PHONON_LOCK_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child %v\n%s", err, out)
	}
}

func TestLockHeldChild(t *testing.T) {
	if os.Getenv("PHONON_LOCK_CHILD") != "1" {
		t.Skip()
	}
	_, err := HoldLock(os.Getenv("PHONON_LOCK_DIR"), "gemma2")
	if err == nil {
		t.Fatal("acquired held lock")
	}
}

func TestPrefetchRejectsPathEscape(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("x")
	sum := sha256.Sum256(payload)
	called := false
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, errString("unexpected http")
	})}
	art := Artifact{Name: "tokenizer.json", URL: "http://prefetch.invalid/tok", SHA256: hex.EncodeToString(sum[:])}
	if err := Prefetch(context.Background(), "../gemma2", dir, []Artifact{art}, client); err == nil || called {
		t.Fatalf("model err %v called %v", err, called)
	}
	bad := art
	bad.Name = "../tokenizer.json"
	if err := Prefetch(context.Background(), "gemma2", dir, []Artifact{bad}, client); err == nil || called {
		t.Fatalf("name err %v called %v", err, called)
	}
	for _, name := range []string{".", "/", ".."} {
		if err := Prefetch(context.Background(), name, dir, []Artifact{art}, client); err == nil || called {
			t.Fatalf("model %q err %v called %v", name, err, called)
		}
		dot := art
		dot.Name = name
		if err := Prefetch(context.Background(), "gemma2", dir, []Artifact{dot}, client); err == nil || called {
			t.Fatalf("artifact %q err %v called %v", name, err, called)
		}
	}
	outside := filepath.Join(filepath.Dir(dir), "tokenizer.json")
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("wrote %s: %v", outside, err)
	}
}

func TestPrefetchClientHasTimeouts(t *testing.T) {
	c := prefetchHTTPClient()
	if c.Timeout <= 0 {
		t.Fatal("no client timeout")
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout <= 0 || tr.TLSHandshakeTimeout <= 0 {
		t.Fatalf("transport %+v", c.Transport)
	}
}

func TestArtifactsPinnedAndArchive(t *testing.T) {
	if !Pinned("gemma2") || !Pinned("qwen3") {
		t.Fatalf("expected pinned gemma2=%v qwen3=%v", Pinned("gemma2"), Pinned("qwen3"))
	}
	if Pinned("none") || Pinned("") || Pinned("unknown") {
		t.Fatal("invalid or disabled model reported pinned")
	}
	if got := artifactsFor("windows", "amd64", "", "gemma2"); got != nil {
		t.Fatalf("unsupported platform got %+v", got)
	}
	for _, tc := range []struct {
		goos, goarch, accel, model string
		wantRT                     []string
	}{
		{"darwin", "arm64", "CoreML", "gemma2", []string{"libonnxruntime.dylib"}},
		{"darwin", "amd64", "", "gemma2", []string{"libonnxruntime.dylib"}},
		{"linux", "amd64", "", "qwen3", []string{"libonnxruntime.so"}},
		{"linux", "amd64", "OpenVINO", "qwen3", []string{"libonnxruntime.so"}},
		{"linux", "amd64", "CUDA", "qwen3", []string{"libonnxruntime.so", "libonnxruntime_providers_shared.so", "libonnxruntime_providers_cuda.so"}},
		{"linux", "amd64", "MIGraphX", "qwen3", []string{"libonnxruntime.so", "libonnxruntime_providers_shared.so", "libonnxruntime_providers_migraphx.so"}},
		{"linux", "amd64", "MIGraphX", "gemma2", []string{"libonnxruntime.so", "libonnxruntime_providers_shared.so", "libonnxruntime_providers_migraphx.so"}},
		{"linux", "arm64", "", "qwen3", []string{"libonnxruntime.so"}},
		{"linux", "arm64", "CUDA", "qwen3", []string{"libonnxruntime.so"}},
	} {
		arts := artifactsFor(tc.goos, tc.goarch, tc.accel, tc.model)
		if len(arts) <= len(tc.wantRT) {
			t.Fatalf("%s/%s/%s %s arts = %+v", tc.goos, tc.goarch, tc.accel, tc.model, arts)
		}
		for i, wantName := range tc.wantRT {
			if arts[i].Name != wantName {
				t.Fatalf("%s/%s/%s %s rt[%d] = %s, want %s", tc.goos, tc.goarch, tc.accel, tc.model, i, arts[i].Name, wantName)
			}
			if !isRuntimeArtifact(arts[i].Name) {
				t.Fatalf("expected runtime routing for %s", arts[i].Name)
			}
		}
		for _, a := range arts {
			if !strings.HasPrefix(a.URL, "https://") || len(a.SHA256) != 64 {
				t.Fatalf("artifact %s bad URL/SHA: %+v", a.Name, a)
			}
			if a.ArchiveEntry != "" && len(a.ArchiveSHA256) != 64 {
				t.Fatalf("artifact %s bad archive SHA: %+v", a.Name, a)
			}
		}
	}
	gemmaArts := Artifacts("gemma2")
	var gemmaNames []string
	for _, a := range gemmaArts {
		gemmaNames = append(gemmaNames, a.Name)
	}
	joined := strings.Join(gemmaNames, ",")
	if !strings.Contains(joined, "model_quantized.onnx") || !strings.Contains(joined, "model_quantized.onnx_data") {
		t.Fatalf("gemma names %v", gemmaNames)
	}
}

func TestPrefetchZipExtraction(t *testing.T) {
	dir := t.TempDir()
	entryName := "ai/onnxruntime/native/osx-x64/libonnxruntime.dylib"
	binData := []byte("fake-ort-dylib-binary")
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, err := zw.Create(entryName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(binData); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()

	sumHex := func(b []byte) string {
		d := sha256.Sum256(b)
		return hex.EncodeToString(d[:])
	}
	hits := 0
	serveCorrupt := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if serveCorrupt {
			w.Write([]byte("not-a-zip"))
			return
		}
		w.Write(zipBytes)
	}))
	defer srv.Close()

	art := Artifact{
		Name:          "libonnxruntime.dylib",
		URL:           srv.URL + "/ort.jar",
		SHA256:        sumHex(binData),
		ArchiveEntry:  entryName,
		ArchiveSHA256: sumHex(zipBytes),
	}
	if err := Prefetch(context.Background(), "gemma2", dir, []Artifact{art}, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Fatalf("hits = %d, want 1", hits)
	}
	dest := filepath.Join(dir, "runtime", ortVersion, "libonnxruntime.dylib")
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != string(binData) {
		t.Fatalf("extracted = %q, err = %v", got, err)
	}
	pid := strconv.Itoa(os.Getpid())
	for _, left := range []string{dest + ".tmp." + pid, dest + ".archive.tmp." + pid} {
		if _, err := os.Stat(left); !os.IsNotExist(err) {
			t.Fatalf("temp file left behind: %s", left)
		}
	}

	// Cache hit makes no HTTP requests.
	if err := Prefetch(context.Background(), "gemma2", dir, []Artifact{art}, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Fatalf("cache hit made request, hits = %d", hits)
	}

	// Empty ArchiveSHA256 fails before any request.
	badMeta := art
	badMeta.ArchiveSHA256 = ""
	if err := Prefetch(context.Background(), "gemma2", dir, []Artifact{badMeta}, srv.Client()); err == nil || hits != 1 {
		t.Fatalf("empty archive sha256: err=%v hits=%d", err, hits)
	}

	// Bad archive SHA-256 fails before zip parsing.
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	serveCorrupt = true
	if err := Prefetch(context.Background(), "gemma2", dir, []Artifact{art}, srv.Client()); err == nil || !strings.Contains(err.Error(), "archive sha256 mismatch") {
		t.Fatalf("corrupt archive err = %v", err)
	}
	for _, left := range []string{dest + ".tmp." + pid, dest + ".archive.tmp." + pid} {
		if _, err := os.Stat(left); !os.IsNotExist(err) {
			t.Fatalf("corrupt archive left temp file: %s", left)
		}
	}

	// Bad extracted entry SHA-256 deletes temp file.
	serveCorrupt = false
	badEntry := art
	badEntry.SHA256 = strings.Repeat("ab", 32)
	if err := Prefetch(context.Background(), "gemma2", dir, []Artifact{badEntry}, srv.Client()); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("bad entry digest err = %v", err)
	}
	for _, left := range []string{dest + ".tmp." + pid, dest + ".archive.tmp." + pid} {
		if _, err := os.Stat(left); !os.IsNotExist(err) {
			t.Fatalf("bad entry digest left temp file: %s", left)
		}
	}
}

func TestPrefetchMultiEntryArchiveDedup(t *testing.T) {
	sumHex := func(b []byte) string {
		d := sha256.Sum256(b)
		return hex.EncodeToString(d[:])
	}

	files := map[string][]byte{
		"ort.so":      []byte("main-ort-so-bytes"),
		"shared.so":   []byte("shared-provider-bytes"),
		"provider.so": []byte("gpu-provider-bytes"),
	}

	var tgzBuf bytes.Buffer
	gw := gzip.NewWriter(&tgzBuf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "pkg/libonnxruntime.so",
		Typeflag: tar.TypeSymlink,
		Linkname: "libonnxruntime.so.1.23.2",
	}); err != nil {
		t.Fatal(err)
	}
	tgzMap := map[string]string{
		"ort.so":      "pkg/libonnxruntime.so.1.23.2",
		"shared.so":   "pkg/libonnxruntime_providers_shared.so",
		"provider.so": "pkg/libonnxruntime_providers_cuda.so",
	}
	for k, entry := range tgzMap {
		data := files[k]
		if err := tw.WriteHeader(&tar.Header{
			Name:     entry,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(data)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	tgzBytes := tgzBuf.Bytes()

	var whlBuf bytes.Buffer
	zw := zip.NewWriter(&whlBuf)
	whlMap := map[string]string{
		"ort.so":      "onnxruntime/capi/libonnxruntime.so.1.23.2",
		"shared.so":   "onnxruntime/capi/libonnxruntime_providers_shared.so",
		"provider.so": "onnxruntime/capi/libonnxruntime_providers_migraphx.so",
	}
	for k, entry := range whlMap {
		fw, err := zw.Create(entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(files[k]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	whlBytes := whlBuf.Bytes()

	var tgzHits, whlHits int
	corruptTgz := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cuda.tgz":
			tgzHits++
			if corruptTgz {
				w.Write([]byte("not-gzip"))
				return
			}
			w.Write(tgzBytes)
		case "/migraphx.whl":
			whlHits++
			w.Write(whlBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Multi-entry .tgz fetches once for 3 runtime .so files.
	cudaDir := t.TempDir()
	cudaArts := []Artifact{
		{Name: "libonnxruntime.so", URL: srv.URL + "/cuda.tgz", SHA256: sumHex(files["ort.so"]), ArchiveEntry: tgzMap["ort.so"], ArchiveSHA256: sumHex(tgzBytes)},
		{Name: "libonnxruntime_providers_shared.so", URL: srv.URL + "/cuda.tgz", SHA256: sumHex(files["shared.so"]), ArchiveEntry: tgzMap["shared.so"], ArchiveSHA256: sumHex(tgzBytes)},
		{Name: "libonnxruntime_providers_cuda.so", URL: srv.URL + "/cuda.tgz", SHA256: sumHex(files["provider.so"]), ArchiveEntry: tgzMap["provider.so"], ArchiveSHA256: sumHex(tgzBytes)},
	}
	if err := Prefetch(context.Background(), "gemma2", cudaDir, cudaArts, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if tgzHits != 1 {
		t.Fatalf("cuda tgzHits = %d, want 1", tgzHits)
	}
	for _, tc := range []struct {
		name string
		want []byte
	}{
		{"libonnxruntime.so", files["ort.so"]},
		{"libonnxruntime_providers_shared.so", files["shared.so"]},
		{"libonnxruntime_providers_cuda.so", files["provider.so"]},
	} {
		p := filepath.Join(cudaDir, "runtime", ortVersion, tc.name)
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, tc.want) {
			t.Fatalf("%s = %q, err=%v", tc.name, got, err)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(cudaDir, "runtime", ortVersion, "*.tmp.*")); len(matches) != 0 {
		t.Fatalf("temp files left behind: %v", matches)
	}
	// Cache hit makes 0 requests.
	if err := Prefetch(context.Background(), "gemma2", cudaDir, cudaArts, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if tgzHits != 1 {
		t.Fatalf("cache hit re-downloaded tgz, hits = %d", tgzHits)
	}

	// Missing entry in .tgz returns error and leaves no temp files.
	missingDir := t.TempDir()
	missingArt := cudaArts[0]
	missingArt.ArchiveEntry = "pkg/libonnxruntime.so" // symlink in tarball, must not match TypeReg
	if err := Prefetch(context.Background(), "gemma2", missingDir, []Artifact{missingArt}, srv.Client()); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing tgz entry err = %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(missingDir, "runtime", ortVersion, "*.tmp.*")); len(matches) != 0 {
		t.Fatalf("temp files left after missing entry: %v", matches)
	}

	// Corrupt .tgz SHA-256 fails and cleans up temp files.
	corruptDir := t.TempDir()
	corruptTgz = true
	if err := Prefetch(context.Background(), "gemma2", corruptDir, cudaArts, srv.Client()); err == nil || !strings.Contains(err.Error(), "archive sha256 mismatch") {
		t.Fatalf("corrupt tgz err = %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(corruptDir, "runtime", ortVersion, "*.tmp.*")); len(matches) != 0 {
		t.Fatalf("temp files left after corrupt tgz: %v", matches)
	}

	// 2. Multi-entry .whl fetches once for 3 runtime .so files.
	migDir := t.TempDir()
	migArts := []Artifact{
		{Name: "libonnxruntime.so", URL: srv.URL + "/migraphx.whl", SHA256: sumHex(files["ort.so"]), ArchiveEntry: whlMap["ort.so"], ArchiveSHA256: sumHex(whlBytes)},
		{Name: "libonnxruntime_providers_shared.so", URL: srv.URL + "/migraphx.whl", SHA256: sumHex(files["shared.so"]), ArchiveEntry: whlMap["shared.so"], ArchiveSHA256: sumHex(whlBytes)},
		{Name: "libonnxruntime_providers_migraphx.so", URL: srv.URL + "/migraphx.whl", SHA256: sumHex(files["provider.so"]), ArchiveEntry: whlMap["provider.so"], ArchiveSHA256: sumHex(whlBytes)},
	}
	if err := Prefetch(context.Background(), "gemma2", migDir, migArts, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if whlHits != 1 {
		t.Fatalf("whlHits = %d, want 1", whlHits)
	}
	for _, tc := range []struct {
		name string
		want []byte
	}{
		{"libonnxruntime.so", files["ort.so"]},
		{"libonnxruntime_providers_shared.so", files["shared.so"]},
		{"libonnxruntime_providers_migraphx.so", files["provider.so"]},
	} {
		p := filepath.Join(migDir, "runtime", ortVersion, tc.name)
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, tc.want) {
			t.Fatalf("%s = %q, err=%v", tc.name, got, err)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(migDir, "runtime", ortVersion, "*.tmp.*")); len(matches) != 0 {
		t.Fatalf("temp files left behind in migDir: %v", matches)
	}
}

func TestAccelFromDevices(t *testing.T) {
	has := func(names ...string) func(string) bool {
		set := map[string]bool{}
		for _, n := range names {
			set[n] = true
		}
		return func(n string) bool { return set[n] }
	}
	cases := []struct {
		goos, goarch, dev, want string
		ok                      bool
	}{
		{"linux", "amd64", "nvidiactl", "CUDA", true},
		{"linux", "amd64", "nvidia1", "CUDA", true},
		{"linux", "amd64", "kfd", "MIGraphX", true},
		{"linux", "amd64", "accel/accel0", "OpenVINO", true},
		{"linux", "amd64", "dri/renderD128", "OpenVINO", true},
		{"linux", "amd64", "", "", false},
		{"darwin", "arm64", "", "CoreML", true},
		{"darwin", "amd64", "nvidia0", "", false},
	}
	for _, tc := range cases {
		var exists func(string) bool
		if tc.dev == "" {
			exists = has()
		} else {
			exists = has(tc.dev)
		}
		ok, name := accelFromDevices(tc.goos, tc.goarch, exists)
		if ok != tc.ok || name != tc.want {
			t.Fatalf("%s/%s %q = %v %q, want %v %q", tc.goos, tc.goarch, tc.dev, ok, name, tc.ok, tc.want)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errRead
}

var errRead = errString("read")

type errString string

func (e errString) Error() string { return string(e) }
