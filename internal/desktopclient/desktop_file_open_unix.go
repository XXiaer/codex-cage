//go:build !windows

package desktopclient

import (
	"context"
	"errors"
	"runtime"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func launchHostFile(ctx context.Context, path string, directory bool) error {
	cmd := HostOpenCommand(ctx, runtime.GOOS, path, directory)
	host.HideCommandWindow(cmd)
	if err := cmd.Run(); err != nil {
		return errors.New("无法打开本机文件或文件管理器，请检查默认应用和文件权限")
	}
	return nil
}
