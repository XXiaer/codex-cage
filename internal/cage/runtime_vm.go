//go:build !cage_cloud

package cage

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

// ContainerOnly identifies the Linux service shipped with the lightweight client.
const ContainerOnly = false

// A launch record is retired after ha.pid is published. Check in that order
// so the transition cannot hide a live process from stop or storage migration.
func limaProcessesRunning(dir string) (bool, error) {
	if err := store.CheckHostAgentLaunch(dir); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return false, err
		}
		return true, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == filenames.HostAgentStartingPID || !strings.HasSuffix(name, ".pid") {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid < 1 {
			return false, ErrInstanceRecordInvalid
		}
		// ReadPIDFile also checks boot identity and PID reuse, but removes
		// dead records. Avoid that cleanup during ordinary status polling.
		if !profileProcessAlive(pid) {
			continue
		}
		owner, err := store.ReadPIDFile(path)
		if err != nil || owner > 0 {
			return owner > 0, err
		}
	}
	return false, nil
}
