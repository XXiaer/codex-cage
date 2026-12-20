//go:build !windows

package desktopclient

import (
	"errors"
	"os"
	"syscall"
)

func LockController(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func UnlockController(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

func ControllerLockContended(err error) bool { return errors.Is(err, syscall.EWOULDBLOCK) }

func detachedProcessAttributes(bool, windowVisibility) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

func breakawayRefused(error) bool { return false }
