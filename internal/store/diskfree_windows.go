//go:build windows

package store

import "golang.org/x/sys/windows"

// diskFree is the bytes the calling user can still write on the volume that
// holds dir. ok is false when the volume would not say.
func diskFree(dir string) (free uint64, ok bool) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var avail uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, nil, nil); err != nil {
		return 0, false
	}
	return avail, true
}
