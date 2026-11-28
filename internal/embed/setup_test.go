package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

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
	if _, err := os.Stat(filepath.Join(dir, "models", "gemma2", "tokenizer.json.tmp")); !os.IsNotExist(err) {
		t.Fatalf("tmp left behind: %v", err)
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
	if _, statErr := os.Stat(filepath.Join(dir, "models", "gemma2", "tokenizer.json.tmp")); !os.IsNotExist(statErr) {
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

func TestConfigAndProbe(t *testing.T) {
	root := t.TempDir()
	old := configRoot
	configRoot = root
	t.Cleanup(func() { configRoot = old })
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
	if err := os.WriteFile(mem, []byte("MemTotal:       16777216 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldMem := meminfoPath
	meminfoPath = mem
	t.Cleanup(func() { meminfoPath = oldMem })
	h := Probe()
	if h.RAMGB != 16 {
		t.Fatalf("ram %d", h.RAMGB)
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
	if err := os.WriteFile(lock, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prog, []byte("40\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	active, pct := DownloadStatus(dir, "gemma2")
	active2, pct2 := DownloadStatus(dir, "gemma2")
	if !active || !active2 || pct != 40 || pct2 != 40 || hits != 0 {
		t.Fatalf("active %v %v pct %d %d hits %d", active, active2, pct, pct2, hits)
	}

	if err := os.WriteFile(lock, []byte("999999999"), 0o644); err != nil {
		t.Fatal(err)
	}
	active, pct = DownloadStatus(dir, "gemma2")
	if active || pct != 0 || hits != 0 {
		t.Fatalf("dead pid active %v pct %d hits %d", active, pct, hits)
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
