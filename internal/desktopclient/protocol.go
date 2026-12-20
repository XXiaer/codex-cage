package desktopclient

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

const CookieName = "cage_session"

type ControlFile struct {
	Port       int                `json:"port"`
	Token      string             `json:"token"`
	PID        int                `json:"pid"`
	Controller ControllerIdentity `json:"controller"`
}

func RandomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Only the local launcher possesses the controller token. Its independent
// cookie jar carries this proof; the browser and SSH tickets never receive it.
func TrustedViewProof(token string) string {
	digest := sha256.Sum256([]byte("trusted desktop view\x00" + token))
	return hex.EncodeToString(digest[:])
}

// remoteDesktopProof authenticates a desktop client that established its
// session via SSH server-entry. Browsers and paired phones never receive it.
func RemoteDesktopProof(token string) string {
	digest := sha256.Sum256([]byte("trusted remote desktop\x00" + token))
	return hex.EncodeToString(digest[:])
}

const ControlProtocol = 1

type ControllerIdentity struct {
	Version  string `json:"version"`
	Build    string `json:"build"`
	Protocol int    `json:"protocol"`
	PID      int    `json:"pid"`
}

func CurrentController() (ControllerIdentity, error) {
	build, err := version.ExecutableIdentity()
	return ControllerIdentity{Version: version.Version, Build: build, Protocol: ControlProtocol, PID: os.Getpid()}, err
}

func (identity ControllerIdentity) Matches(other ControllerIdentity) bool {
	return identity.Build != "" && identity.Build == other.Build && identity.Protocol == other.Protocol
}

type LaunchResponse struct {
	ConfigPath     string             `json:"config_path,omitempty"`
	ClientOnly     bool               `json:"client_only,omitempty"`
	DesktopGateway bool               `json:"desktop_gateway,omitempty"`
	SessionID      string             `json:"session_id,omitempty"`
	URL            string             `json:"url"`
	Controller     ControllerIdentity `json:"controller"`
}

// Upper bound for one probe of the environment's running state.
const vmProbeTimeout = 15 * time.Second
