package childenv

import "syscall"

// prSetDumpable is PR_SET_DUMPABLE from linux/prctl.h.
const prSetDumpable = 4

// HideOwn stops other programs of the same user reading this process's environment and memory through /proc. A browser
// started with Clean could otherwise look up the variables it wasn't given. A child gets its own setting back when it
// starts, so this doesn't affect browsers. Root can still read everything.
func HideOwn() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0); errno != 0 {
		return errno
	}
	return nil
}
