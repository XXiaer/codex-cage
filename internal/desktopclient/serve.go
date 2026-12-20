package desktopclient

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
)

// Serve runs only this machine's connection service. No local workload
// configuration, installer or environment is created.
func Serve(configPath string) error {
	return withListener(configPath, ClientDiagnosticProfile(filepath.Dir(configPath)), func(l *Listener) error {
		life, cancel := context.WithCancel(context.Background())
		defer cancel()
		g := NewGateway(l.Profile)
		g.ClientOnly = true
		s := &Endpoint{State: &State{}, Remote: g, Profile: l.Profile, ConfigPath: l.ConfigPath, AppUpdateConfigPath: l.ConfigPath,
			Token: l.Token, Session: l.Session, Origin: l.Origin, ClientOnly: true,
			Lifetime: func() context.Context { return life },
		}
		g.UIApprovalAsk = s.UIApprovals.Ask
		defer s.UIApprovals.Close()
		defer g.Close()
		identity, err := l.Publish()
		if err != nil {
			return err
		}
		s.Identity = identity
		defer os.Remove(filepath.Join(l.Profile, "control.json"))
		return l.Serve(func(shutdown func()) http.Handler {
			s.Shutdown = shutdown
			current := EndpointSource(func() *Endpoint { return s })
			return current.Handler(current.Routes(), nil)
		}, cancel, nil)
	})
}
