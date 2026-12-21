//go:build !windows

package store

import "syscall"

// diskFree is the bytes an unprivileged process can still write on the volume
// that holds dir. ok is false when the volume would not say; callers then
// proceed without the number.
func diskFree(dir string) (free uint64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	// The two fields have different widths per GOOS; widen both.
	return uint64(st.Bavail) * uint64(st.Bsize), true
}
