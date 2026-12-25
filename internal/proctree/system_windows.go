package proctree

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// System is the running system's process table. Its first lookup takes one
// snapshot, which every later lookup reads the name and the parent from; the
// process itself is read anew each time.
func System() Table { return &windowsTable{} }

type entry struct {
	name string
	ppid int
}

// stillActive is STILL_ACTIVE, the exit code of a process that has not
// exited.
const stillActive = 259

type windowsTable struct {
	entries map[int]entry
	err     error
	once    sync.Once
}

// processQueryLimitedInformation is PROCESS_QUERY_LIMITED_INFORMATION, the
// access GetProcessTimes and the command-line query need.
const processQueryLimitedInformation = 0x1000

func (t *windowsTable) Lookup(pid int) (Process, error) {
	t.once.Do(func() { t.entries, t.err = snapshot() })
	if t.err != nil {
		return Process{}, t.err
	}
	e, ok := t.entries[pid]
	if !ok || pid <= 0 || pid > math.MaxUint32 {
		return Process{}, fmt.Errorf("process %d not found", pid)
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return Process{}, fmt.Errorf("process %d: %w", pid, err)
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	// A process that exited opens as long as anyone holds a handle to it.
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return Process{}, fmt.Errorf("process %d: %w", pid, err)
	}
	if code != stillActive {
		return Process{}, fmt.Errorf("process %d has exited", pid)
	}
	var created, exited, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return Process{}, fmt.Errorf("process %d: %w", pid, err)
	}
	return Process{
		PID: pid, PPID: e.ppid, Name: e.name,
		Start: uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime),
		Args:  commandLine(h),
	}, nil
}

func snapshot() (map[int]entry, error) {
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = syscall.CloseHandle(snap) }()
	entries := map[int]entry{}
	pe := syscall.ProcessEntry32{Size: uint32(unsafe.Sizeof(syscall.ProcessEntry32{}))}
	for err = syscall.Process32First(snap, &pe); err == nil; err = syscall.Process32Next(snap, &pe) {
		entries[int(pe.ProcessID)] = entry{
			ppid: int(pe.ParentProcessID),
			name: strings.ToLower(syscall.UTF16ToString(pe.ExeFile[:])),
		}
	}
	if !errors.Is(err, syscall.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return entries, nil
}

// The command-line query: ProcessCommandLineInformation (Windows 8.1 and
// later) needs only PROCESS_QUERY_LIMITED_INFORMATION. ntdll is a KnownDLL
// every process has mapped, so the loader returns that module and searches
// no folder.
const (
	processCommandLineInformation = 60
	statusInfoLengthMismatch      = 0xC0000004
)

var ntQueryInformationProcess = syscall.NewLazyDLL("ntdll.dll").NewProc("NtQueryInformationProcess")

// unicodeString is the NT UNICODE_STRING header the query writes first, in
// its C layout.
type unicodeString struct { //nolint:govet // the field order is the C struct's
	Length        uint16
	MaximumLength uint16
	Buffer        *uint16
}

// commandLine reads a process's command line and splits it by
// CommandLineToArgvW's rules
// (https://learn.microsoft.com/windows/win32/api/winternl/nf-winternl-ntqueryinformationprocess).
// Any failure, or a length that does not fit the buffer, is no arguments.
func commandLine(h syscall.Handle) []string {
	if ntQueryInformationProcess.Find() != nil {
		return nil
	}
	var size uint32
	for range 4 {
		// uint64 words keep the UNICODE_STRING header pointer-aligned.
		size = (max(size, 1024) + 7) &^ 7
		buf := make([]uint64, size/8)
		var got uint32
		status, _, _ := ntQueryInformationProcess.Call(uintptr(h), processCommandLineInformation,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(size), uintptr(unsafe.Pointer(&got)))
		if uint32(status) == statusInfoLengthMismatch { //nolint:gosec // an NTSTATUS is 32 bits
			size = got
			continue
		}
		if status != 0 {
			return nil
		}
		return argsOf(buf, size)
	}
	return nil
}

// argsOf reads the UNICODE_STRING at the start of buf, size bytes, whose
// text must lie inside buf, and splits it.
func argsOf(buf []uint64, size uint32) []string {
	header := (*unicodeString)(unsafe.Pointer(&buf[0]))
	start := uintptr(unsafe.Pointer(&buf[0]))
	text := uintptr(unsafe.Pointer(header.Buffer))
	n := uintptr(header.Length)
	if header.Buffer == nil || n%2 != 0 || text < start+unsafe.Sizeof(unicodeString{}) || text+n > start+uintptr(size) {
		return nil
	}
	line := syscall.UTF16ToString(unsafe.Slice(header.Buffer, n/2))
	args, err := splitCommandLine(line)
	if err != nil || len(args) == 0 {
		return nil
	}
	return args
}

// splitCommandLine splits line by CommandLineToArgvW's rules.
func splitCommandLine(line string) ([]string, error) {
	if line == "" {
		return nil, nil
	}
	p, err := syscall.UTF16PtrFromString(line)
	if err != nil {
		return nil, err
	}
	var argc int32
	argv, err := syscall.CommandLineToArgv(p, &argc)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(argv)))) }()
	// The answer is argc pointers, more than the 8192 the syscall
	// package's array type spells when the line holds that many.
	ptrs := unsafe.Slice((**uint16)(unsafe.Pointer(argv)), argc)
	args := make([]string, argc)
	for i, a := range ptrs {
		args[i] = utf16PtrToString(a)
	}
	return args, nil
}

// utf16PtrToString reads the NUL-terminated UTF-16 text at p.
func utf16PtrToString(p *uint16) string {
	n := 0
	for ptr := unsafe.Pointer(p); *(*uint16)(ptr) != 0; n++ {
		ptr = unsafe.Add(ptr, 2)
	}
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}
