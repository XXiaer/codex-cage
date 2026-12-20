// SPDX-FileCopyrightText: 2026 Claude Cage contributors
// SPDX-License-Identifier: MIT

package processid

import (
	"strconv"

	"golang.org/x/sys/windows"
)

// StartToken identifies the process currently using pid across PID reuse.
func StartToken(pid int) string {
	if pid <= 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return ""
	}
	return strconv.FormatInt(created.Nanoseconds(), 10)
}
