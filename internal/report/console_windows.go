//go:build windows

package report

import (
	"syscall"
	"unsafe"
)

// enableVirtualTerminalProcessing is ENABLE_VIRTUAL_TERMINAL_PROCESSING; the
// report prints ANSI colour sequences, and the legacy Windows console needs the
// flag to interpret them instead of showing "←[32m".
const enableVirtualTerminalProcessing = 0x0004

var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procGetStdHandle   = kernel32.NewProc("GetStdHandle")
	procGetConsoleMode = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode = kernel32.NewProc("SetConsoleMode")
)

// init enables ANSI colours when stdout is a console. Any failure is ignored:
// Windows Terminal and modern consoles already handle the sequences.
func init() {
	const stdOutputHandle = ^uintptr(10) // -11 (STD_OUTPUT_HANDLE)

	h, _, _ := procGetStdHandle.Call(stdOutputHandle)
	if h == 0 || h == ^uintptr(0) {
		return
	}
	var mode uint32
	if r, _, _ := procGetConsoleMode.Call(h, uintptr(unsafe.Pointer(&mode))); r == 0 {
		return
	}
	_, _, _ = procSetConsoleMode.Call(h, uintptr(mode|enableVirtualTerminalProcessing))
}
