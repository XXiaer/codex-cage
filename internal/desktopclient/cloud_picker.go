package desktopclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// ClientProjectShare is a desktop-local grant. Only ID crosses the tunnel.
type ClientProjectShare struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	GuestPath string `json:"guest_path"`
	Readonly  bool   `json:"readonly"`
}

type ClientShareRequest struct {
	Token    string `json:"token"`
	Path     string `json:"path"`
	Readonly *bool  `json:"readonly"`
}

// Only a native picker helper holding the private controller credential may
// create a grant. A browser session can enumerate or revoke its own grants.
func (ft NativeFiles) ShareNativeCloudProject(path string, readonly bool) (ClientProjectShare, error) {
	var result ClientProjectShare
	client, current, err := ft.open()
	if err != nil {
		return result, err
	}
	defer client.Close()
	if current.Mode != "remote" {
		return result, errors.New("请先选择远程 Cage")
	}
	client.HTTP.Timeout = 35 * time.Second
	body, err := json.Marshal(ClientShareRequest{Token: client.Record.Token, Path: path, Readonly: &readonly})
	if err != nil {
		return result, err
	}
	req, err := http.NewRequest("POST", client.Origin+"/api/client/project-shares", bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	req.Header.Set("Origin", client.Origin)
	req.Header.Set("Content-Type", "application/json")
	response, err := client.HTTP.Do(req)
	if err != nil {
		return result, errors.New("共享本机项目失败，请核对连接")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
		return result, errors.New("无法共享本机项目：" + strings.TrimSpace(string(data)))
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 32<<10)).Decode(&result); err != nil {
		return result, errors.New("本机 Cage 返回了无效的共享结果，请重新查看共享列表")
	}
	return result, nil
}
