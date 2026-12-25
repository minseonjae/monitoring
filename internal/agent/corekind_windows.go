//go:build windows

package agent

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetLogicalProcessorInformationEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetLogicalProcessorInformationEx")

// coreKinds asks Windows for the cores and caches. Run once at start-up.
func coreKinds() string {
	const relationAll = 0xffff
	// Without a buffer the call fails and only tells the size.
	var size uint32
	_, _, _ = procGetLogicalProcessorInformationEx.Call(relationAll, 0, uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return ""
	}
	buf := make([]byte, size)
	ok, _, _ := procGetLogicalProcessorInformationEx.Call(relationAll, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || int(size) > len(buf) {
		return ""
	}
	return parseCoreKinds(buf[:size])
}
