package host

import (
	"errors"

	"golang.org/x/sys/windows"
)

// The PIDs checked here are Cage's own processes, which the same user can
// always open for limited queries. Access denied means the PID was reused by
// another account or a protected system process. Unknown failures stay
// conservative.
func ProcessExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return !errors.Is(err, windows.ERROR_INVALID_PARAMETER) && !errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h, &code) != nil || code == 259
}
