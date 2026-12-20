package desktopclient

import (
	"net/http"

	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func (s *Endpoint) AppAbout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		JSONReply(w, version.CurrentBuild())
		return
	}
	path := s.AppUpdateConfigPath
	if path == "" {
		path = s.ConfigPath
	}
	JSONReply(w, s.Updater.CheckAbout(r.Context(), path))
}
