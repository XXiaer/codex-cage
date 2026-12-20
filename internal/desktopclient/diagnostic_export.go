package desktopclient

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

// ExportDiagnostics works without a running controller. A reachable
// controller authenticates through the native launch ticket; offline recovery
// exports host logs only. No raw configuration is exported.
func ExportDiagnostics(configPath, destination string) error {
	return (NativeFiles{ConfigPath: configPath}).ExportDiagnostics(destination)
}

func (ft NativeFiles) ExportDiagnostics(destination string) error {
	return ft.exportDiagnostics(destination, false)
}

// ExportAgentDiagnostics pins the owning local workload and uses its native
// launcher proof. The output is exclusive even if another writer races it.
func ExportAgentDiagnostics(configPath, destination string) error {
	return (NativeFiles{ConfigPath: configPath, ConnectionID: "local"}).exportDiagnostics(destination, true)
}

func (ft NativeFiles) exportDiagnostics(destination string, agentLocal bool) error {
	configPath, connectionID := ft.ConfigPath, ft.ConnectionID
	if ft.clientOnly && connectionID == "local" {
		return errors.New("轻量客户端不支持导出本机环境的诊断包")
	}
	if !filepath.IsAbs(destination) {
		return errors.New("请选择本机绝对保存路径")
	}
	profile := filepath.Dir(configPath)
	dir := filepath.Dir(destination)
	f, err := os.CreateTemp(dir, ".cage-diagnostics-*.zip")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err = host.ProtectFile(temp); err != nil {
		f.Close()
		return err
	}
	export := func() error {
		var c *Controller
		var e error
		if agentLocal {
			c, e = AgentConnect(context.Background(), configPath)
		} else {
			c, e = ConnectController(profile)
		}
		if e != nil {
			if connectionID != "" && connectionID != "local" {
				return errors.New("远程连接不可用，无法导出云端诊断包")
			}
			if ft.clientOnly {
				return diagnostics.New(ClientDiagnosticProfile(profile)).Export(f, version.Version, nil, "controller unavailable; client logs only")
			}
			store := diagnostics.New(profile)
			if e := store.ImportLegacy(profile); e != nil {
				return e
			}
			return store.Export(f, version.Version, nil, "controller unavailable or invalid; host logs only")
		}
		defer c.Close()
		if !agentLocal {
			if _, err := ft.bind(c); err != nil {
				return err
			}
		}
		c.HTTP.Timeout = 30 * time.Second
		req, _ := http.NewRequest("GET", c.Origin+"/api/diagnostics/export", nil)
		if agentLocal {
			req.Header.Set(ConnectionHeader, "local")
		}
		response, e := c.HTTP.Do(req)
		if e != nil {
			return e
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			return errors.New("诊断包导出未完成，请重新打开 Cage 后重试")
		}
		if response.Header.Get("Content-Type") != "application/zip" {
			return errors.New("当前后台尚不支持诊断导出，请重启应用")
		}
		n, e := io.Copy(f, io.LimitReader(response.Body, (MaxDiagnosticBundle+1)))
		if n > MaxDiagnosticBundle {
			return errors.New("诊断包超过允许大小")
		}
		return e
	}
	err = export()
	if err == nil && !ft.clientOnly {
		err = addDesktopDiagnosticFile(f, profile)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	archive, err := zip.OpenReader(temp)
	if err != nil {
		return errors.New("诊断包未完整生成，请重新导出")
	}
	_ = archive.Close()
	if agentLocal {
		return os.Link(temp, destination)
	}
	// Never follow a destination symlink or replace a directory.
	if st, e := os.Lstat(destination); e == nil && !st.Mode().IsRegular() {
		return errors.New("请选择普通文件作为保存位置")
	}
	return os.Rename(temp, destination)
}

// Two independently bounded 40 MiB stores plus guest logs and ZIP metadata.
const MaxDiagnosticBundle int64 = 96 << 20
