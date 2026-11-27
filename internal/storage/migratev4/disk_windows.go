//go:build windows

package migratev4

import (
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

func diskFree(path string) (uint64, error) {
	var free uint64
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")
	r, _, e := proc.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&free)), 0, 0)
	if r == 0 {
		return 0, e
	}
	return free, nil
}

// sameFilesystem compares the volume names of two paths.
func sameFilesystem(a, b string) bool {
	return strings.EqualFold(filepath.VolumeName(a), filepath.VolumeName(b))
}
