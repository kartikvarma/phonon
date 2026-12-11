package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"phonon/internal/query"
)

const (
	defaultVecTmpTTL = 5 * time.Minute
	vecTmpMaxSweep   = time.Minute
	vecTmpMinSweep   = 5 * time.Millisecond
)

func (d *Daemon) tmpTTL() time.Duration {
	if d.vecTmpTTL > 0 {
		return d.vecTmpTTL
	}
	return defaultVecTmpTTL
}

func (d *Daemon) needsTensorSpill(resp query.Response) bool {
	if resp.Tokens == nil || len(resp.Tokens.Tensor) == 0 {
		return false
	}
	if d.vecInlineMax > 0 && len(resp.Tokens.Tensor) > d.vecInlineMax {
		return true
	}
	if ((len(resp.Tokens.Tensor)+2)/3)*4+64*1024 > query.MaxFrame {
		return true
	}
	body, err := json.Marshal(resp)
	return err != nil || len(body) > query.MaxFrame
}

func (d *Daemon) writeVecTmp(data []byte) (string, error) {
	d.cleanupTmp(false)
	stateDir, err := ensureStateDir(d.root)
	if err != nil {
		return "", err
	}
	tmpDir := filepath.Join(stateDir, "tmp")
	if err := ensureDir(tmpDir); err != nil {
		return "", err
	}
	fd, err := unix.Open(tmpDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	dirFile := os.NewFile(uintptr(fd), tmpDir)
	defer dirFile.Close()
	if err := stateDirMatches(dirFile, tmpDir); err != nil {
		return "", err
	}

	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(rnd[:])
	tmpName := ".vec-" + id + ".tmp"
	finalName := "vec-" + id + ".bin"
	dirfd := int(dirFile.Fd())

	tfd, err := unix.Openat(dirfd, tmpName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(tfd), tmpName)
	removeTmp := true
	defer func() {
		if removeTmp {
			_ = unix.Unlinkat(dirfd, tmpName, 0)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := unix.Renameat(dirfd, tmpName, dirfd, finalName); err != nil {
		return "", fmt.Errorf("rename tmp tensor: %w", err)
	}
	removeTmp = false
	return filepath.Join(tmpDir, finalName), nil
}

func (d *Daemon) cleanupTmp(all bool) {
	stateDir := filepath.Join(d.root, ".phonon")
	sfd, err := unix.Open(stateDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return
	}
	stateFile := os.NewFile(uintptr(sfd), stateDir)
	defer stateFile.Close()
	if err := stateDirMatches(stateFile, stateDir); err != nil {
		return
	}

	tfd, err := unix.Openat(int(stateFile.Fd()), "tmp", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return
	}
	tmpPath := filepath.Join(stateDir, "tmp")
	tmpFile := os.NewFile(uintptr(tfd), tmpPath)
	defer tmpFile.Close()
	if err := stateDirMatches(tmpFile, tmpPath); err != nil {
		return
	}

	entries, err := tmpFile.ReadDir(-1)
	if err != nil {
		return
	}
	ttl := d.tmpTTL()
	tmpFD := int(tmpFile.Fd())
	for _, entry := range entries {
		name := entry.Name()
		isVec := (strings.HasPrefix(name, "vec-") && strings.HasSuffix(name, ".bin")) ||
			(strings.HasPrefix(name, ".vec-") && strings.HasSuffix(name, ".tmp"))
		if !isVec {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(tmpFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			continue
		}
		if all {
			_ = unix.Unlinkat(tmpFD, name, 0)
			continue
		}
		info, err := entry.Info()
		if err == nil && time.Since(info.ModTime()) >= ttl {
			_ = unix.Unlinkat(tmpFD, name, 0)
		}
	}
}

func (d *Daemon) tmpLoop(ctx context.Context) {
	interval := d.tmpTTL() / 2
	if interval < vecTmpMinSweep {
		interval = vecTmpMinSweep
	}
	if interval > vecTmpMaxSweep {
		interval = vecTmpMaxSweep
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			d.cleanupTmp(false)
		}
	}
}
