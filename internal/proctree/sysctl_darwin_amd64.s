#include "textflag.h"

// The trampoline sysctl calls through syscall6: a jump to libSystem's
// sysctl, which the linker binds from the dynamic import.
TEXT libc_sysctl_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_sysctl(SB)
GLOBL	·sysctlTrampolineAddr(SB), RODATA, $8
DATA	·sysctlTrampolineAddr(SB)/8, $libc_sysctl_trampoline<>(SB)
