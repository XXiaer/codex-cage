package desktopclient

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func LockController(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
}

func UnlockController(f *os.File) error {
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, new(windows.Overlapped))
}

func ControllerLockContended(err error) bool { return errors.Is(err, windows.ERROR_LOCK_VIOLATION) }

func detachedProcessAttributes(breakaway bool, visibility windowVisibility) *syscall.SysProcAttr {
	flags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
	if breakaway {
		flags |= windows.CREATE_BREAKAWAY_FROM_JOB
	}
	// CREATE_NO_WINDOW suppresses a console. HideWindow also hides the GUI
	// on its first ShowWindow call, so only request it for background work.
	return &syscall.SysProcAttr{HideWindow: visibility == WindowHidden, CreationFlags: flags}
}

// CreateProcess fails with access denied when the caller's job does not
// permit CREATE_BREAKAWAY_FROM_JOB.
func breakawayRefused(err error) bool { return errors.Is(err, windows.ERROR_ACCESS_DENIED) }
