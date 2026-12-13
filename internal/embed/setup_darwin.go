//go:build darwin

package embed

import "golang.org/x/sys/unix"

func sysctlRAMGB() (int, bool) {
	n, err := unix.SysctlUint64("hw.memsize")
	if err != nil || n == 0 {
		return 0, false
	}
	return int(n / (1 << 30)), true
}
