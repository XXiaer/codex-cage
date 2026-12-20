package workbench

import (
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

func (s *Server) hostGrantStore() *desktopclient.HostGrants {
	s.hostGrantsOnce.Do(func() { s.hostGrants = &desktopclient.HostGrants{Path: filepath.Join(s.profile, "host-grants.json")} })
	return s.hostGrants
}
