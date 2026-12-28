//go:build unix

package safefile

import "syscall"

// nonblock keeps the open from waiting on a pipe that took a file's place after it was checked.
const nonblock = syscall.O_NONBLOCK
