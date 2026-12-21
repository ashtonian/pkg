package process

import (
	"errors"
	"os"
	"syscall"
)

// groupGone reports a kill error that means the group has no live process
// left. macOS reports EPERM for a group whose only members are zombies, as
// it is once the leader exits, as well as for one whose live members the
// caller may not signal; the two cannot be told apart.
func groupGone(err error) bool {
	gone := errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM)
	return gone
}

// awaitExit blocks until process pid has exited and leaves it unreaped, so
// its PID and group ID stay reserved until cmd.Wait reaps it.
func awaitExit(pid int) (err error) {
	queue, err := syscall.Kqueue()
	if err != nil {
		err = os.NewSyscallError("kqueue", err)
		return err
	}
	defer func() {
		closeErr := syscall.Close(queue)
		if closeErr != nil {
			err = errors.Join(err, os.NewSyscallError("close kqueue", closeErr))
		}
	}()
	exit := syscall.Kevent_t{
		Ident:  uint64(pid),
		Filter: syscall.EVFILT_PROC,
		Flags:  syscall.EV_ADD | syscall.EV_ONESHOT,
		Fflags: syscall.NOTE_EXIT,
	}
	_, err = syscall.Kevent(queue, []syscall.Kevent_t{exit}, nil, nil)
	if errors.Is(err, syscall.ESRCH) {
		// It exited before the registration and stays a zombie until reaped.
		return nil
	}
	if err != nil {
		err = os.NewSyscallError("kevent", err)
		return err
	}
	events := make([]syscall.Kevent_t, 1)
	for {
		_, err = syscall.Kevent(queue, nil, events, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			err = os.NewSyscallError("kevent", err)
			return err
		}
		return nil
	}
}
