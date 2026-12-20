//go:build !linux && !windows

// SPDX-License-Identifier: Apache-2.0

package socketpath

// UnixPathMax includes the terminating NUL.
const UnixPathMax = 104
