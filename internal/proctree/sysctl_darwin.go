package proctree

import (
	"syscall"
	_ "unsafe" // for go:linkname
)

// The libSystem sysctl binding, the mechanism the Go toolchain and
// golang.org/x/sys use on macOS: Apple supports calls into libSystem, not
// its raw system call traps, and a binary that used a trap broke on macOS
// 10.12 (golang/go#16570). It builds with CGO_ENABLED=0.

// syscall6 is the runtime's libSystem call, which package syscall exports
// for this use (syscall/syscall_darwin.go).
//
//go:linkname syscall6 syscall.syscall6
func syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

// sysctlTrampolineAddr is the address of the assembly trampoline that jumps
// to libSystem's sysctl (sysctl_darwin_*.s).
var sysctlTrampolineAddr uintptr

//go:cgo_import_dynamic libc_sysctl sysctl "/usr/lib/libSystem.B.dylib"
