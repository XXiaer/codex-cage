//go:build cage_cloud

package workbench

import (
	"context"
	"os"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/shared/guestidentity"
)

// The container service never switches the process-wide Lima home.
func workloadChildEnv() []string { return os.Environ() }
func workloadEnv() []string      { return os.Environ() }

// Reject VM operations even when an old profile contains VM metadata.
func checkVirGLHost() error { return cage.ErrContainerOnly }
func (*Server) abandonedVMRunning(context.Context, string) (bool, error) {
	return false, cage.ErrContainerOnly
}
func (*Server) hookCurrentLima(context.Context, string) (guestprofile.IdentityInfo, error) {
	return guestprofile.IdentityInfo{}, cage.ErrContainerOnly
}
func (*Server) hookRotateLima(context.Context, string, *guestidentity.Identity) (*guestidentity.Identity, bool, error) {
	return nil, false, cage.ErrContainerOnly
}
func (*Server) writeHostnameMetadata(context.Context, string, *guestprofile.Profile, string, string) error {
	return cage.ErrContainerOnly
}

func startupFailure(action string, err error, output, lower string) error {
	return desktopInstallFailure(action, err, output, lower)
}
