package process

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// groupGone reports a kill error that means the group has no process left.
func groupGone(err error) bool {
	gone := errors.Is(err, syscall.ESRCH)
	return gone
}

// waitPID is waitid's P_PID: wait for the one process the ID names.
const waitPID = 1

// awaitExit blocks until process pid has exited and leaves it unreaped, so
// its PID and group ID stay reserved until cmd.Wait reaps it.
func awaitExit(pid int) error {
	var info [128]byte // siginfo_t
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, waitPID, uintptr(pid), uintptr(unsafe.Pointer(&info)), syscall.WEXITED|syscall.WNOWAIT, 0, 0)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			err := os.NewSyscallError("waitid", errno)
			return err
		}
		return nil
	}
}
