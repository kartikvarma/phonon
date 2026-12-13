package embed

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const defaultMeminfo = "/proc/meminfo"

// meminfoPath points Probe at a temp file instead of /proc/meminfo.
var meminfoPath = defaultMeminfo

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
	if err := validateModel(model); err != nil {
		return err
	}
	if len(artifacts) == 0 {
		return fmt.Errorf("no artifacts")
	}
	for _, a := range artifacts {
		if err := validateArtifactName(a.Name); err != nil {
			return err
		}
		if a.SHA256 == "" {
			return fmt.Errorf("empty sha256 for %s", a.Name)
		}
		if a.ArchiveEntry != "" && a.ArchiveSHA256 == "" {
			return fmt.Errorf("empty archive sha256 for %s", a.Name)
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
		client = prefetchHTTPClient()
	}
	archives := map[string]string{}
	defer func() {
		for _, p := range archives {
			_ = os.Remove(p)
		}
	}()
	n := len(artifacts)
	for i, a := range artifacts {
		if err := downloadArtifact(ctx, client, a, artifactPath(cacheDir, model, a.Name), progressPath, i, n, archives); err != nil {
			return err
		}
	}
	writeProgress(progressPath, 100)
	return nil
}

func validateModel(model string) error {
	return validateName(model, "model")
}

func validateArtifactName(name string) error {
	return validateName(name, "artifact")
}

func validateName(name, kind string) error {
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid %s %q", kind, name)
	}
	return nil
}

func prefetchHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Minute,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
	}
}

func isRuntimeArtifact(name string) bool {
	return strings.HasPrefix(name, "libonnxruntime") && (strings.HasSuffix(name, ".dylib") || strings.HasSuffix(name, ".so"))
}

func artifactPath(cacheDir, model, name string) string {
	if isRuntimeArtifact(name) {
		return filepath.Join(cacheDir, "runtime", ortVersion, name)
	}
	return filepath.Join(cacheDir, "models", model, name)
}

func downloadArtifact(ctx context.Context, client *http.Client, a Artifact, dest, progressPath string, index, n int, archives map[string]string) error {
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
	if sum, err := hashFile(dest); err == nil && strings.EqualFold(sum, strings.TrimSpace(a.SHA256)) {
		writeProgress(progressPath, base+span)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	pid := strconv.Itoa(os.Getpid())
	tmp := dest + ".tmp." + pid
	if a.ArchiveEntry == "" {
		if err := downloadToFile(ctx, client, a.URL, a.Name, tmp, progressPath, base, span); err != nil {
			return err
		}
	} else {
		arcKey := a.URL + "\x00" + strings.ToLower(strings.TrimSpace(a.ArchiveSHA256))
		dlPath, cached := archives[arcKey]
		if !cached {
			dlPath = dest + ".archive.tmp." + pid
			if err := downloadToFile(ctx, client, a.URL, a.Name, dlPath, progressPath, base, span); err != nil {
				return err
			}
			arcSum, err := hashFile(dlPath)
			if err != nil {
				os.Remove(dlPath)
				return err
			}
			if !strings.EqualFold(arcSum, strings.TrimSpace(a.ArchiveSHA256)) {
				os.Remove(dlPath)
				return fmt.Errorf("archive sha256 mismatch for %s", a.Name)
			}
			archives[arcKey] = dlPath
		}
		if err := extractArchiveEntry(dlPath, a.ArchiveEntry, tmp); err != nil {
			return err
		}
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

func downloadToFile(ctx context.Context, client *http.Client, rawURL, name, destPath, progressPath string, base, span int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", name, resp.Status)
	}
	f, err := os.Create(destPath)
	if err != nil {
		return err
	}
	if err := copyProgress(f, resp.Body, resp.ContentLength, progressPath, base, span); err != nil {
		f.Close()
		os.Remove(destPath)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(destPath)
		return err
	}
	return nil
}

func extractArchiveEntry(archivePath, entryName, destPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	var magic [2]byte
	n, readErr := io.ReadFull(f, magic[:])
	f.Close()
	if readErr == nil && n == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		return extractTarGzEntry(archivePath, entryName, destPath)
	}
	return extractZipEntry(archivePath, entryName, destPath)
}

func extractTarGzEntry(archivePath, entryName, destPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("archive entry %q missing", entryName)
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeReg && hdr.Name == entryName {
			return writeStreamFile(destPath, tr)
		}
	}
}

func extractZipEntry(archivePath, entryName, destPath string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		if zf.Name != entryName {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		defer rc.Close()
		return writeStreamFile(destPath, rc)
	}
	return fmt.Errorf("archive entry %q missing", entryName)
}

func writeStreamFile(destPath string, r io.Reader) error {
	out, err := os.Create(destPath)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		os.Remove(destPath)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(destPath)
		return err
	}
	return nil
}

var (
	procMu   sync.Mutex
	procHeld = map[string]*os.File{}
)

func lockBusy(path string) error {
	return fmt.Errorf("%s: prefetch in progress", filepath.Base(path))
}

func flockBusy(err error) bool {
	return errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK)
}

// createLock holds an exclusive flock until releaseLock. The flock, not the
// PID inside the file, decides whether a download is live. procHeld covers
// two callers in one process, where a second flock can succeed.
func createLock(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if flockBusy(err) {
			return lockBusy(path)
		}
		return err
	}
	if err := writeLockPID(f); err != nil {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		f.Close()
		return err
	}
	procMu.Lock()
	if _, ok := procHeld[path]; ok {
		procMu.Unlock()
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		f.Close()
		return lockBusy(path)
	}
	procHeld[path] = f
	procMu.Unlock()
	return nil
}

func writeLockPID(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err := f.WriteString(strconv.Itoa(os.Getpid()))
	return err
}

func releaseLock(path string) {
	procMu.Lock()
	f := procHeld[path]
	delete(procHeld, path)
	procMu.Unlock()
	if f == nil {
		return
	}
	_ = os.Remove(path)
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
	f.Close()
}

// HoldLock acquires the prefetch lock until release. DownloadStatus reports
// the model active while the lock is held.
func HoldLock(cacheDir, model string) (func(), error) {
	if err := validateModel(model); err != nil {
		return nil, err
	}
	dir := filepath.Join(cacheDir, "models")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, model+".lock")
	if err := createLock(path); err != nil {
		return nil, err
	}
	return func() { releaseLock(path) }, nil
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
// A lock is active only while its flock is held. A leftover PID file is not.
func DownloadStatus(cacheDir, model string) (active bool, pct int) {
	if err := validateModel(model); err != nil {
		return false, 0
	}
	path := filepath.Join(cacheDir, "models", model+".lock")
	procMu.Lock()
	_, held := procHeld[path]
	procMu.Unlock()
	if !held {
		f, err := os.Open(path)
		if err != nil {
			return false, 0
		}
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
			f.Close()
			return false, 0
		}
		f.Close()
		if !flockBusy(err) {
			return false, 0
		}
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

func writeProgress(path string, pct int) {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(pct)), 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// Config is os.UserConfigDir()/phonon/config.json.
// PHONON_CONFIG_DIR replaces the user config directory for one process.
type Config struct {
	Model       string `json:"model"`
	Dims        int    `json:"dims"`
	Accelerator string `json:"accelerator"`
}

// CacheDir is os.UserCacheDir()/phonon, the same directory OpenBackend calls cacheDir.
// PHONON_CACHE_DIR replaces that directory for one process.
func CacheDir() (string, error) {
	if d := os.Getenv("PHONON_CACHE_DIR"); d != "" {
		return d, nil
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
	root := os.Getenv("PHONON_CONFIG_DIR")
	if root == "" {
		var err error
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
	// A test fixture replaces meminfoPath. Production darwin reads hw.memsize
	// and does not look for /proc/meminfo first.
	if meminfoPath != defaultMeminfo || runtime.GOOS != "darwin" {
		if n, ok := readMeminfoGB(meminfoPath); ok {
			return n
		}
	}
	if n, ok := sysctlRAMGB(); ok {
		return n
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

func detectAccel() (bool, string) {
	return accelFromDevices(runtime.GOOS, runtime.GOARCH, func(name string) bool {
		_, err := os.Stat("/dev/" + name)
		return err == nil
	})
}

func accelFromDevices(goos, goarch string, exists func(string) bool) (bool, string) {
	switch goos {
	case "darwin":
		if goarch == "arm64" {
			return true, "CoreML"
		}
	case "linux":
		if exists("nvidia0") || exists("nvidiactl") || exists("nvidia1") {
			return true, "CUDA"
		}
		if exists("kfd") {
			return true, "MIGraphX"
		}
		if exists("accel/accel0") || exists("dri/renderD128") {
			return true, "OpenVINO"
		}
	}
	return false, ""
}

var startPrefetch = func(cmd *exec.Cmd) error { return cmd.Start() }

// SpawnPrefetch starts `phonon prefetch --model <id>` in a new session and does not wait.
func SpawnPrefetch(exe, model string) error {
	cmd := exec.Command(exe, "prefetch", "--model", model)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var logFile *os.File
	if err := validateModel(model); err == nil {
		if cache, err := CacheDir(); err == nil {
			dir := filepath.Join(cache, "models")
			if os.MkdirAll(dir, 0o755) == nil {
				f, err := os.OpenFile(filepath.Join(dir, model+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
				if err == nil {
					logFile = f
					cmd.Stdout = f
					cmd.Stderr = f
				}
			}
		}
	}
	err := startPrefetch(cmd)
	if logFile != nil {
		logFile.Close()
	}
	return err
}
