package desktopclient

import (
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
)

type ConnectionTransport struct {
	Base http.RoundTripper
	Id   string
}

func (t ConnectionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.Header.Set(ConnectionHeader, t.Id)
	return t.Base.RoundTrip(copy)
}

func (t ConnectionTransport) CloseIdleConnections() {
	if closer, ok := t.Base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// NativeFiles captures the picker target. The connection used to verify
// the controller also carries the file, so switching hosts cannot retarget it.
type NativeFiles struct {
	ConfigPath   string
	ConnectionID string
	clientOnly   bool
}

func RemoteFiles(configPath, connectionID string) NativeFiles {
	return NativeFiles{ConfigPath: configPath, ConnectionID: connectionID, clientOnly: true}
}

func (target NativeFiles) open() (*Controller, ClientContext, error) {
	c, err := ConnectController(filepath.Dir(target.ConfigPath))
	if err != nil {
		return nil, ClientContext{}, err
	}
	view, err := target.bind(c)
	if err != nil {
		c.Close()
		return nil, ClientContext{}, err
	}
	return c, view, nil
}

// A native picker captures the connection before the user selects a file.
// Matching it here prevents a slow picker from sending that file to a newly
// selected server. Native calls from old local builds may omit it only locally.
func (target NativeFiles) bind(c *Controller) (ClientContext, error) {
	expected := target.ConnectionID
	var current ClientContext
	if target.clientOnly != c.Launch.ClientOnly || (target.clientOnly || c.Launch.ConfigPath != "") && !SameControllerConfig(c.Launch.ConfigPath, target.ConfigPath) {
		return current, errors.New("文件传递的后台与当前客户端或配置不匹配，请重新打开工作台")
	}
	if target.clientOnly {
		want, err := CurrentController()
		if err != nil || !want.Matches(c.Launch.Controller) || c.Launch.DesktopGateway || expected == "" || expected == "local" {
			return current, errors.New("请先连接远程主机，再重新选择文件")
		}
	}
	entry, err := url.Parse(c.Launch.URL)
	if err != nil {
		return current, err
	}
	if status, err := c.Call("POST", "/api/session", map[string]string{"token": entry.Fragment}, nil); err != nil || status != http.StatusOK {
		return current, errors.New("无法建立文件传递会话，请重新打开工作台")
	}
	status, err := c.Call("GET", "/api/client/context", nil, &current)
	if err == nil && status == http.StatusNotFound && expected == "" && !target.clientOnly {
		return ClientContext{Mode: "local", ConnectionID: "local"}, nil
	}
	if err != nil || status != http.StatusOK {
		return current, errors.New("无法核对当前文件传递连接")
	}
	if target.clientOnly && (!current.ClientOnly || current.Mode != "remote") {
		return current, errors.New("当前轻量客户端没有选中的远程主机")
	}
	if current.DesktopGateway && (expected == "" || current.Mode == "none") {
		return current, errors.New("请先选择工作环境，再重新进行文件操作")
	}
	if current.Mode == "remote" && (expected == "" || current.State.State != "connected") {
		return current, errors.New("远程连接不可用，请重新连接后选择文件")
	}
	if expected != "" && expected != current.ConnectionID {
		return current, errors.New("连接已经切换，请在当前主机重新选择文件")
	}
	c.ConnectionID = current.ConnectionID
	c.HTTP.Transport = ConnectionTransport{Base: c.HTTP.Transport, Id: current.ConnectionID}
	return current, nil
}

func ClientDownloadProfile(profile string, current ClientContext) (string, error) {
	if current.Mode != "remote" {
		return profile, nil
	}
	if !RemoteInstanceID.MatchString(current.InstanceID) {
		return "", errors.New("远程实例身份无效")
	}
	return filepath.Join(profile, "remote-downloads", current.InstanceID), nil
}
