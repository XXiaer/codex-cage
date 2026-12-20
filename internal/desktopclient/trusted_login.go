package desktopclient

import (
	"net/http"
)

func (s *Endpoint) HasTrustedView(r *http.Request) bool {
	c, err := r.Cookie(s.CookieName() + "-desktop")
	return err == nil && EqualSecret(c.Value, TrustedViewProof(s.Token))
}

func (s *Endpoint) HasRemoteDesktopView(r *http.Request) bool {
	c, err := r.Cookie(s.CookieName() + "-remote-desktop")
	return err == nil && EqualSecret(c.Value, RemoteDesktopProof(s.Token))
}

// hasPluginControlView reports whether r comes from the local desktop window or
// an SSH-authenticated desktop client gateway.
func (s *Endpoint) HasPluginControlView(r *http.Request) bool {
	return s.HasTrustedView(r) || s.HasRemoteDesktopView(r)
}

type TrustedLoginRequest struct {
	Action       string `json:"action"`
	ConnectionID string `json:"connection_id,omitempty"`
	Token        string `json:"token,omitempty"`
	InstanceID   string `json:"instance_id,omitempty"`
	Password     string `json:"password,omitempty"`
}

// Domain errors travel as data through the authenticated launcher client, which
// deliberately discards HTTP error bodies. Neither credential reaches the web UI.
type TrustedLoginReply struct {
	Error string `json:"error,omitempty"`
}

func (d *DesktopGateway) trustedLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "需要 POST 请求", 405)
		return
	}
	var in TrustedLoginRequest
	if !ReadJSON(w, r, &in) {
		return
	}
	d.change.Lock()
	defer d.change.Unlock()
	session, remote, err := d.acquire(in.ConnectionID)
	local, ok := d.local.(interface{ OpenLocalController() (*Controller, error) })
	if err != nil || remote || !ok {
		http.Error(w, "请返回当前本机工作台", 409)
		return
	}
	c, err := local.OpenLocalController()
	if err != nil {
		http.Error(w, "本机后台无法连接", 503)
		return
	}
	defer c.Close()
	if c.Origin != session.Origin {
		http.Error(w, "本机后台已切换", 409)
		return
	}
	in.Token, in.InstanceID = c.Record.Token, session.Manifest.InstanceID
	var reply TrustedLoginReply
	status, err := c.CallContext(r.Context(), "POST", "/api/desktop-local/trusted-login", in, &reply)
	if err != nil || status != http.StatusOK {
		http.Error(w, "本机后台未接受登录请求，请确认已更新 Cage", 409)
		return
	}
	if reply.Error != "" {
		http.Error(w, reply.Error, 409)
		return
	}
	JSONReply(w, map[string]bool{"ok": true})
}
