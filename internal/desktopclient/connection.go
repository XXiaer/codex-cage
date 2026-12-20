package desktopclient

import (
	"regexp"

	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

const ConnectionHeader = "X-Cage-Connection"

type ClientContext struct {
	DesktopGateway  bool                       `json:"desktop_gateway,omitempty"`
	WindowOnly      bool                       `json:"window_only,omitempty"`
	Candidate       *DesktopCandidate          `json:"candidate,omitempty"`
	ClientOnly      bool                       `json:"client_only"`
	Mode            string                     `json:"mode"`
	ClientPlatform  string                     `json:"client_platform"`
	ConnectionID    string                     `json:"connection_id"`
	State           remotehost.ConnectionState `json:"connection"`
	InstanceID      string                     `json:"instance_id,omitempty"`
	HostID          string                     `json:"host_id,omitempty"`
	HostFingerprint string                     `json:"host_fingerprint,omitempty"`
	ServerPlatform  string                     `json:"server_platform"`
	Name            string                     `json:"name,omitempty"`
}

type DesktopCandidate struct {
	ID         string                     `json:"id"`
	Mode       string                     `json:"mode"`
	Connection remotehost.ConnectionState `json:"connection"`
}

var RemoteInstanceID = regexp.MustCompile(`^[a-f0-9]{64}$`)
