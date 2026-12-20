// Package storagepath describes private storage locations and their journal.
// File sharing checks these paths even when no local workload runtime is linked.
package storagepath

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

type Record struct {
	Directory string   `json:"directory"`
	ID        string   `json:"id"`
	Backups   []string `json:"backups,omitempty"`
}

const LocationFile = "environment-storage.json"

const PendingFile = "environment-storage-pending.json"

type Move struct {
	Next Record
	// Previous anchor is retained when the old storage is a directory.
	// If it was a link, only the link is discarded after commit.
	PreviousCustom bool
	Runtime        string     `json:",omitempty"`
	Transition     Transition `json:",omitempty"`
}

func ReadRecord(profile string) (Record, error) {
	var r Record
	b, err := os.ReadFile(filepath.Join(profile, LocationFile))
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal(b, &r); err != nil || !filepath.IsAbs(r.Directory) || !ValidID(r.ID) {
		return Record{}, errors.New("Cage 环境存储配置损坏，请先恢复配置")
	}
	return r, nil
}

func ValidID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

// Resolve the existing prefix too: both a new data directory and an offline
// project grant can have a final component which does not exist yet.
func Physical(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("请选择绝对路径")
	}
	path = filepath.Clean(path)
	real, err := paths.Resolve(path)
	if err == nil {
		return real, nil
	}
	if !os.IsNotExist(err) || filepath.Dir(path) == path {
		return "", err
	}
	if _, err = os.Lstat(path); err == nil || !os.IsNotExist(err) {
		return "", errors.New("目录包含无法解析的链接")
	}
	parent, err := Physical(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func Contains(parent, child string) bool {
	rel, err := filepath.Rel(paths.Fold(filepath.Clean(parent)), paths.Fold(filepath.Clean(child)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func Overlap(a, b string) bool {
	return Contains(a, b) || Contains(b, a)
}

// Private reports every externally located copy, including old
// disks retained for recovery. The main profile itself is already private.
func Private(profile string) ([]string, error) {
	r, err := ReadRecord(profile)
	if err != nil {
		return nil, err
	}
	private := append([]string(nil), r.Backups...)
	if r.Directory != "" {
		private = append(private, r.Directory)
	} else if _, e := os.Readlink(Anchor(profile)); e == nil {
		real, e := paths.Resolve(Anchor(profile))
		if e != nil {
			return nil, e
		}
		private = append(private, real)
	}
	// A partially copied environment must also be protected from new shares.
	b, err := os.ReadFile(filepath.Join(profile, PendingFile))
	if errors.Is(err, os.ErrNotExist) {
		return private, nil
	}
	if err != nil {
		return nil, err
	}
	var p Move
	if err = json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return append(private, p.Next.Directory), nil
}

func Anchor(profile string) string { return filepath.Join(profile, "state") }

// Transition identifies one cold move. Runtime state is captured before
// the journal is published and survives process termination with that journal.
type Transition struct {
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Destination string          `json:"destination"`
	Backup      string          `json:"backup"`
	State       json.RawMessage `json:"state,omitempty"`
}
