package workbench

import (
	"errors"
	"net/http"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

func (s *Server) launch(w http.ResponseWriter, kind string, run func() error) {
	s.launchFrom(w, desktopclient.JobInitiatorDesktop, kind, run)
}

func (s *Server) launchRequest(w http.ResponseWriter, r *http.Request, kind string, run func() error) {
	s.launchFrom(w, desktopclient.RequestInitiator(r), kind, run)
}

func (s *Server) launchRequestWithTarget(w http.ResponseWriter, r *http.Request, kind, target string, run func() error) {
	s.launchFromTarget(w, desktopclient.RequestInitiator(r), kind, target, run)
}

func (s *Server) launchFrom(w http.ResponseWriter, initiator, kind string, run func() error) {
	s.launchFromTarget(w, initiator, kind, "", run)
}

func (s *Server) launchFromTarget(w http.ResponseWriter, initiator, kind, target string, run func() error) {
	job, err := s.submitJobWithInitiatorTarget(initiator, kind, target, run)
	switch {
	case errors.Is(err, errJobsClosed):
		http.Error(w, "后台正在更新，请重新打开 Cage。", http.StatusServiceUnavailable)
	case errors.Is(err, errJobBusy):
		http.Error(w, "另一个操作仍在进行，请稍候", http.StatusConflict)
	case err != nil:
		requestError(w, err)
	default:
		jsonReply(w, job)
	}
}
