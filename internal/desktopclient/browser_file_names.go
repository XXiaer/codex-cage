package desktopclient

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

const BrowserFileLimit int64 = 2 << 30

var BrowserFileID = regexp.MustCompile(`^[a-fA-F0-9]{8}(?:-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)

func BrowserFileName(name string) bool {
	return len(name) <= 255 && BrowserDownloadName(name)
}

func BrowserDownloadName(name string) bool {
	return name != "" && len(name) <= 1024 && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00\r\n")
}

type BrowserDownloadInfo struct {
	Target    string `json:"target,omitempty"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	State     string `json:"state"`
	Path      string `json:"path,omitempty"`
	Retryable bool   `json:"retryable,omitempty"`
	Error     string `json:"error,omitempty"`
}

// A file replaced by a symlink must not turn a download action into an arbitrary
// host read. The selected file is checked again after opening it.
func OpenDownloadedFile(path string) (*os.File, error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, errors.New("下载文件不可用")
	}
	dir := filepath.Clean(filepath.Dir(path))
	parent, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if !paths.Equal(paths.Host(filepath.Clean(parent)), paths.Host(dir)) {
		return nil, errors.New("下载目录已被替换")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		file.Close()
		return nil, errors.New("下载文件已变化")
	}
	return file, nil
}
