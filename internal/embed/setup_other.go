//go:build !darwin

package embed

func sysctlRAMGB() (int, bool) { return 0, false }
