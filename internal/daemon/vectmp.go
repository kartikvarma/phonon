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
	if ((len(resp.Tokens.Tensor)+2)/3)*4 >= query.MaxFrame {
		return true
	}
	body, err := json.Marshal(resp)
	return err != nil || len(body) > query.MaxFrame
}

func (d *Daemon) spillVecResponse(resp *query.Response, raw []byte) error {
	resp.Tokens.Tensor = nil
	resp.Tokens.TensorPath = filepath.Join(d.root, ".phonon", "tmp", "vec-"+strings.Repeat("0", 32)+".bin")
	body, err := json.Marshal(*resp)
	if err != nil || len(body) > query.MaxFrame {
		if len(resp.Tokens.Shape) < 2 || resp.Tokens.Shape[1] == 0 {
			return fmt.Errorf("response exceeds frame limit")
		}
		origSpans := resp.Tokens.Spans
		origScales := resp.Tokens.Scales
		origN := len(origSpans)
		elemBytes := 2
		if resp.Tokens.DType == "int8" {
			elemBytes = 1
		}
		rowBytes := int(resp.Tokens.Shape[1]) * elemBytes
		origPartial := resp.Partial
		applyCount := func(k int) {
			resp.Tokens.Spans = origSpans[:k]
			if origScales != nil {
				resp.Tokens.Scales = origScales[:k]
			}
			resp.Tokens.Shape[0] = uint32(k)
			resp.Tokens.TokensUsed = k
			resp.Partial = origPartial || k < origN
		}
		lo, hi := 0, origN-1
		for lo < hi {
			mid := lo + (hi-lo+1)/2
			applyCount(mid)
			b, mErr := json.Marshal(*resp)
			if mErr == nil && len(b) <= query.MaxFrame {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		if lo == 0 || lo*rowBytes > len(raw) {
			return fmt.Errorf("response exceeds frame limit")
		}
		applyCount(lo)
		raw = raw[:lo*rowBytes]
	}
	path, err := d.writeVecTmp(raw)
	if err != nil {
		return err
	}
	resp.Tokens.TensorPath = path
	if body, err := json.Marshal(*resp); err != nil || len(body) > query.MaxFrame {
		d.unlinkVecTmp(filepath.Base(path))
		return fmt.Errorf("response exceeds frame limit")
	}
	return nil
}

func (d *Daemon) withRootFD(fn func(rootFD int) error) error {
	d.rootMu.RLock()
	if d.rootFile != nil {
		defer d.rootMu.RUnlock()
		return fn(int(d.rootFile.Fd()))
	}
	d.rootMu.RUnlock()

	fd, err := unix.Open(d.root, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), d.root)
	defer f.Close()
	return fn(int(f.Fd()))
}

func openSubdirAt(parentFD int, name string, create bool) (int, error) {
	fd, err := unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err == unix.ENOENT && create {
		if mkErr := unix.Mkdirat(parentFD, name, 0o700); mkErr != nil && mkErr != unix.EEXIST {
			return -1, mkErr
		}
		fd, err = unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	}
	if err != nil {
		return -1, err
	}
	if create {
		if err := unix.Fchmod(fd, 0o700); err != nil {
			_ = unix.Close(fd)
			return -1, err
		}
	}
	return fd, nil
}

func (d *Daemon) openTmpDirFromRoot(rootFD int, create bool) (*os.File, error) {
	stateFD, err := openSubdirAt(rootFD, ".phonon", create)
	if err != nil {
		return nil, err
	}
	stateFile := os.NewFile(uintptr(stateFD), filepath.Join(d.root, ".phonon"))
	defer stateFile.Close()
	if create && d.afterStateDirOpen != nil {
		d.afterStateDirOpen()
	}
	tmpFD, err := openSubdirAt(int(stateFile.Fd()), "tmp", create)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(tmpFD), filepath.Join(d.root, ".phonon", "tmp")), nil
}

func (d *Daemon) writeVecTmp(data []byte) (string, error) {
	d.cleanupTmp(false)
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(rnd[:])
	tmpName := ".vec-" + id + ".tmp"
	finalName := "vec-" + id + ".bin"

	var outPath string
	err := d.withRootFD(func(rootFD int) error {
		dirFile, err := d.openTmpDirFromRoot(rootFD, true)
		if err != nil {
			return err
		}
		defer dirFile.Close()
		dirfd := int(dirFile.Fd())

		tfd, err := unix.Openat(dirfd, tmpName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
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
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if d.beforeTmpRename != nil {
			d.beforeTmpRename()
		}
		if err := unix.Renameat(dirfd, tmpName, dirfd, finalName); err != nil {
			return fmt.Errorf("rename tmp tensor: %w", err)
		}
		removeTmp = false
		outPath = filepath.Join(d.root, ".phonon", "tmp", finalName)
		return nil
	})
	if err != nil {
		return "", err
	}
	return outPath, nil
}

func (d *Daemon) unlinkVecTmp(name string) {
	_ = d.withRootFD(func(rootFD int) error {
		tmpFile, err := d.openTmpDirFromRoot(rootFD, false)
		if err != nil {
			return err
		}
		defer tmpFile.Close()
		return unix.Unlinkat(int(tmpFile.Fd()), name, 0)
	})
}

func (d *Daemon) cleanupTmp(all bool) {
	_ = d.withRootFD(func(rootFD int) error {
		tmpFile, err := d.openTmpDirFromRoot(rootFD, false)
		if err != nil {
			return err
		}
		defer tmpFile.Close()

		entries, err := tmpFile.ReadDir(-1)
		if err != nil {
			return err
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
			if all {
				var st unix.Stat_t
				if err := unix.Fstatat(tmpFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil && st.Mode&unix.S_IFMT == unix.S_IFREG {
					_ = unix.Unlinkat(tmpFD, name, 0)
				}
				continue
			}
			ffd, err := unix.Openat(tmpFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
			if err != nil {
				continue
			}
			f := os.NewFile(uintptr(ffd), name)
			info, statErr := f.Stat()
			_ = f.Close()
			if statErr == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) >= ttl {
				_ = unix.Unlinkat(tmpFD, name, 0)
			}
		}
		return nil
	})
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
