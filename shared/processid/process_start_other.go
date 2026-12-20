//go:build !windows && !linux && !darwin

// SPDX-FileCopyrightText: 2026 Claude Cage contributors
// SPDX-License-Identifier: MIT

package processid

// StartToken identifies the process currently using pid across PID reuse.
func StartToken(int) string { return "" }
