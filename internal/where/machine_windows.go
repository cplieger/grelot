package where

import (
	"context"
	"syscall"
	"unsafe"
)

// Machine is this machine's value for where.machine, or "" when no source
// names one. The 64-bit view is read so a 32-bit build gets the same value.
func Machine(context.Context) string {
	raw, ok := machineGUID()
	if !ok {
		return ""
	}
	return machineValue(kindWindows, raw)
}

// machineGUID reads HKLM\SOFTWARE\Microsoft\Cryptography's MachineGuid, a
// REG_SZ, from the registry's 64-bit view.
func machineGUID() (string, bool) {
	subkey, err := syscall.UTF16PtrFromString(`SOFTWARE\Microsoft\Cryptography`)
	if err != nil {
		return "", false
	}
	var k syscall.Handle
	if openErr := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, subkey, 0,
		syscall.KEY_QUERY_VALUE|syscall.KEY_WOW64_64KEY, &k); openErr != nil {
		return "", false
	}
	defer func() { _ = syscall.RegCloseKey(k) }()
	name, err := syscall.UTF16PtrFromString("MachineGuid")
	if err != nil {
		return "", false
	}
	size := uint32(128)
	for range 3 {
		buf := make([]uint16, size/2)
		var kind uint32
		n := size
		err := syscall.RegQueryValueEx(k, name, nil, &kind, (*byte)(unsafe.Pointer(&buf[0])), &n)
		switch {
		case err == syscall.ERROR_MORE_DATA: //nolint:errorlint // RegQueryValueEx answers the Errno itself
			size = n + 2
			continue
		case err != nil, kind != syscall.REG_SZ:
			return "", false
		}
		return syscall.UTF16ToString(buf[:n/2]), true
	}
	return "", false
}

// InContainer is false: the container check reads Linux marker files.
func InContainer() bool { return false }
