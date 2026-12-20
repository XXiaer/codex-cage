//go:build cage_cloud

package cage

import (
	"errors"
	"os"
)

// ContainerOnly identifies the Linux service shipped with the lightweight client.
const ContainerOnly = true

// A cloud service cannot verify hostagent ownership. Never treat an
// existing VM directory as idle or allow storage recovery to move it.
func limaProcessesRunning(dir string) (bool, error) {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return false, ErrContainerOnly
}
