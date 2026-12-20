package workbench

import (
	"net/http"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

func (s *Server) savedBrowserDownloads(w http.ResponseWriter, r *http.Request) {
	desktopclient.ServeSavedDownloads(w, s.profile)
}
