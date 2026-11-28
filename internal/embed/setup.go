package embed

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// configRoot and cacheRoot replace the user dirs when tests set them.
// meminfoPath points Probe at a temp file instead of /proc/meminfo.
var (
	configRoot  string
	cacheRoot   string
	meminfoPath = "/proc/meminfo"
)

func init() {
	// Test binaries must not read or write the real user config and cache.
	if !strings.HasSuffix(os.Args[0], ".test") {
		return
	}
	dir, err := os.MkdirTemp("", "phonon-dirs-")
	if err != nil {
		return
	}
	configRoot = dir
	cacheRoot = filepath.Join(dir, "cache")
}

// Hardware is the machine snapshot setup uses to phrase the model prompt.
type Hardware struct {
	RAMGB     int
	Accel     bool
	AccelName string
}

// OfferText is the setup prompt. qwen3 is recommended only when Allowed.
func OfferText(h Hardware) string {
	qwen := "2) qwen3 (not recommended for this hardware)"
	if spec, err := Lookup("qwen3"); err == nil && spec.Allowed(h.RAMGB, h.Accel) {
		qwen = "2) qwen3 (recommended on this hardware for higher code accuracy)"
	}
	return "1) gemma2 (default)\n" + qwen + "\n3) none\n"
}

// Choose returns gemma2, qwen3, or none.
// model skips the prompt. An empty tty line is gemma2.
func Choose(h Hardware, model string, tty io.Reader) (string, error) {
	line := strings.TrimSpace(model)
	if model == "" {
		if tty == nil {
			return "", fmt.Errorf("no model choice")
		}
		s, err := bufio.NewReader(tty).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", err
		}
		line = strings.TrimSpace(s)
	}
	switch line {
	case "", "1", "gemma2":
		return "gemma2", nil
	case "2", "qwen3":
		return "qwen3", nil
	case "3", "none":
		return "none", nil
	default:
		return "", fmt.Errorf("unknown model %q", line)
	}
}

// Prefetch downloads artifacts into cacheDir. An empty list or SHA256 fails
// before any request. A bad digest deletes the temp file.
func Prefetch(ctx context.Context, model, cacheDir string, artifacts []Artifact, client *http.Client) error {
	if len(artifacts) == 0 {
		return fmt.Errorf("no artifacts")
	}
	for _, a := range artifacts {
		if a.SHA256 == "" {
			return fmt.Errorf("empty sha256 for %s", a.Name)
		}
	}
	modelDir := filepath.Join(cacheDir, "models")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		return err
	}
	lockPath := filepath.Join(modelDir, model+".lock")
	if err := createLock(lockPath); err != nil {
		return err
	}
	defer releaseLock(lockPath)
	progressPath := filepath.Join(modelDir, model+".progress")
	if client == nil {
		client = http.DefaultClient
	}
	n := len(artifacts)
	for i, a := range artifacts {
		if err := downloadArtifact(ctx, client, a, artifactPath(cacheDir, model, a.Name), progressPath, i, n); err != nil {
			return err
		}
	}
	writeProgress(progressPath, 100)
	return nil
}

func artifactPath(cacheDir, model, name string) string {
	if name == "libonnxruntime.dylib" || name == "libonnxruntime.so" {
		return filepath.Join(cacheDir, "runtime", ortVersion, name)
	}
	return filepath.Join(cacheDir, "models", model, name)
}

func downloadArtifact(ctx context.Context, client *http.Client, a Artifact, dest, progressPath string, index, n int) error {
	base := 0
	span := 100
	if n > 0 {
		base = index * 100 / n
		span = 100 / n
		if span < 1 {
			span = 1
		}
	}
	writeProgress(progressPath, base)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", a.Name, resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".tmp." + strconv.Itoa(os.Getpid())
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := copyProgress(f, resp.Body, resp.ContentLength, progressPath, base, span); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	sum, err := hashFile(tmp)
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if !strings.EqualFold(sum, strings.TrimSpace(a.SHA256)) {
		os.Remove(tmp)
		return fmt.Errorf("sha256 mismatch for %s", a.Name)
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func createLock(path string) error {
	pid := strconv.Itoa(os.Getpid())
	for try := 0; try < 2; try++ {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			_, werr := f.WriteString(pid)
			cerr := f.Close()
			if werr != nil || cerr != nil {
				releaseLock(path)
				if werr != nil {
					return werr
				}
				return cerr
			}
			return nil
		}
		if !os.IsExist(err) {
			return err
		}
		if lockHeld(path) {
			return fmt.Errorf("%s: prefetch in progress", filepath.Base(path))
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return fmt.Errorf("%s: prefetch in progress", filepath.Base(path))
}

func releaseLock(path string) {
	body, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if strings.TrimSpace(string(body)) != strconv.Itoa(os.Getpid()) {
		return
	}
	os.Remove(path)
}

func lockHeld(path string) bool {
	body, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil {
		return false
	}
	return pidAlive(pid)
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyProgress(dst io.Writer, src io.Reader, total int64, progressPath string, base, span int) error {
	buf := make([]byte, 32<<10)
	var got int64
	last := -1
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			got += int64(n)
			pct := base
			if total > 0 {
				pct = base + int(got*int64(span)/total)
			}
			if pct != last {
				writeProgress(progressPath, pct)
				last = pct
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// DownloadStatus reports an in-progress prefetch. It does not start one.
// A lock is active only while its PID is alive.
func DownloadStatus(cacheDir, model string) (active bool, pct int) {
	body, err := os.ReadFile(filepath.Join(cacheDir, "models", model+".lock"))
	if err != nil {
		return false, 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil || !pidAlive(pid) {
		return false, 0
	}
	raw, err := os.ReadFile(filepath.Join(cacheDir, "models", model+".progress"))
	if err != nil {
		return true, 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return true, 0
	}
	if n < 0 {
		n = 0
	}
	if n > 100 {
		n = 100
	}
	return true, n
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil || proc == nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil || err == syscall.EPERM
}

func writeProgress(path string, pct int) {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	_ = os.WriteFile(path, []byte(strconv.Itoa(pct)), 0o644)
}

// Config is os.UserConfigDir()/phonon/config.json.
type Config struct {
	Model       string `json:"model"`
	Dims        int    `json:"dims"`
	Accelerator string `json:"accelerator"`
}

// CacheDir is os.UserCacheDir()/phonon, the same directory OpenBackend calls cacheDir.
func CacheDir() (string, error) {
	if cacheRoot != "" {
		return cacheRoot, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "phonon"), nil
}

// ConfigPath is the config.json path LoadConfig and SaveConfig use.
func ConfigPath() (string, error) { return configFile() }

func configFile() (string, error) {
	root := configRoot
	var err error
	if root == "" {
		root, err = os.UserConfigDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(root, "phonon", "config.json"), nil
}

// LoadConfig reads the machine config. PHONON_MODEL overrides Model for this process.
func LoadConfig() (Config, error) {
	path, err := configFile()
	if err != nil {
		return Config{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			if m := os.Getenv("PHONON_MODEL"); m != "" {
				return Config{Model: m, Dims: 256, Accelerator: "auto"}, nil
			}
		}
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return Config{}, err
	}
	if m := os.Getenv("PHONON_MODEL"); m != "" {
		cfg.Model = m
	}
	return cfg, nil
}

// SaveConfig writes the machine config.
func SaveConfig(cfg Config) error {
	path, err := configFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// Probe reports RAM and whether an accelerator is present.
func Probe() Hardware {
	h := Hardware{RAMGB: ramGB()}
	h.Accel, h.AccelName = detectAccel()
	return h
}

func ramGB() int {
	if n, ok := readMeminfoGB(meminfoPath); ok {
		return n
	}
	if runtime.GOOS == "darwin" {
		if n, ok := sysctlRAMGB(); ok {
			return n
		}
	}
	return 0
}

func readMeminfoGB(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0, false
		}
		const kibPerGiB = 1024 * 1024
		return int((kb + kibPerGiB/2) / kibPerGiB), true
	}
	return 0, false
}

func sysctlRAMGB() (int, bool) {
	out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || n == 0 {
		return 0, false
	}
	return int(n / (1 << 30)), true
}

func detectAccel() (bool, string) {
	switch runtime.GOOS {
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return true, "CoreML"
		}
	case "linux":
		if _, err := os.Stat("/dev/nvidia0"); err == nil {
			return true, "CUDA"
		}
		if _, err := os.Stat("/dev/kfd"); err == nil {
			return true, "ROCm"
		}
	}
	return false, ""
}

var startPrefetch = func(cmd *exec.Cmd) error { return cmd.Start() }

// SpawnPrefetch starts `phonon prefetch --model <id>` in a new session and does not wait.
func SpawnPrefetch(exe, model string) error {
	cmd := exec.Command(exe, "prefetch", "--model", model)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return startPrefetch(cmd)
}
