package proctree

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unsafe"
)

// System is the running system's process table.
func System() Table { return darwinTable{} }

type darwinTable struct{}

// The sysctl names the reads use (<sys/sysctl.h>).
const (
	ctlKern       = 1
	kernProc      = 14
	kernProcPID   = 1
	kernProcargs2 = 49
)

// The struct kinfo_proc fields read, at their offsets on both darwin/amd64
// and darwin/arm64, whose layouts are the same: p_starttime's tv_sec and
// tv_usec, p_pid, p_comm, and eproc's e_ppid. A read of another length is
// refused.
const (
	kinfoProcSize = 648
	offStartSec   = 0
	offStartUsec  = 8
	offPID        = 40
	offComm       = 243
	commLen       = 17
	offPPID       = 560
)

func (darwinTable) Lookup(pid int) (Process, error) {
	if pid <= 0 || pid > 1<<31-1 {
		return Process{}, fmt.Errorf("process %d not found", pid)
	}
	buf := make([]byte, kinfoProcSize)
	n := uintptr(len(buf))
	if err := sysctl([]int32{ctlKern, kernProc, kernProcPID, int32(pid)}, &buf[0], &n); err != nil {
		return Process{}, fmt.Errorf("process %d: %w", pid, err)
	}
	if n != kinfoProcSize {
		return Process{}, fmt.Errorf("process %d not found", pid)
	}
	if got := cInt32(buf[offPID:]); int(got) != pid {
		return Process{}, fmt.Errorf("process %d: the kernel answered process %d", pid, got)
	}
	sec, usec := cInt64(buf[offStartSec:]), cInt32(buf[offStartUsec:])
	if sec < 0 || usec < 0 {
		return Process{}, fmt.Errorf("process %d: start time before 1970", pid)
	}
	p := Process{
		PID:   pid,
		PPID:  int(cInt32(buf[offPPID:])),
		Name:  cString(buf[offComm : offComm+commLen]),
		Start: uint64(sec)*1_000_000 + uint64(usec),
	}
	if raw, err := readProcargs2(pid); err == nil {
		p.Args = parseProcargs2(raw)
	}
	return p, nil
}

// readProcargs2 reads kern.procargs2 for pid: its argc, executable path and
// arguments, which parseProcargs2 reads with bounds checks.
func readProcargs2(pid int) ([]byte, error) {
	mib := []int32{ctlKern, kernProcargs2, int32(pid)} //nolint:gosec // Lookup checks pid fits a pid_t
	var n uintptr
	if err := sysctl(mib, nil, &n); err != nil {
		return nil, err
	}
	if n == 0 || n > 1<<24 {
		return nil, errors.New("procargs2: no arguments")
	}
	buf := make([]byte, n)
	if err := sysctl(mib, &buf[0], &n); err != nil {
		return nil, err
	}
	return buf[:min(n, uintptr(len(buf)))], nil
}

// cInt32 and cInt64 read a little-endian C int32_t and int64_t: the bits of
// the field, signed.
func cInt32(b []byte) int32 { return int32(binary.LittleEndian.Uint32(b)) } //nolint:gosec // a signed field's own bits

func cInt64(b []byte) int64 { return int64(binary.LittleEndian.Uint64(b)) } //nolint:gosec // a signed field's own bits

// cString is b up to its first NUL.
func cString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// sysctl calls libSystem's sysctl(3) on mib, reading into old, of *oldlen
// bytes, nil to ask the length; no value is set.
func sysctl(mib []int32, old *byte, oldlen *uintptr) error {
	_, _, errno := syscall6(sysctlTrampolineAddr, uintptr(unsafe.Pointer(&mib[0])), uintptr(len(mib)),
		uintptr(unsafe.Pointer(old)), uintptr(unsafe.Pointer(oldlen)), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
