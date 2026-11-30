//go:build unix

package driveset

import "syscall"

func deviceOf(path string) (uint64, bool) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, false
	}
	return uint64(st.Dev), true // Dev is int32 on darwin and uint64 on linux
}
