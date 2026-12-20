package desktopclient

import (
	"net/http"
	"strings"
)

func RequestInitiator(r *http.Request) string {
	if r == nil {
		return JobInitiatorDesktop
	}
	switch r.Header.Get(JobInitiatorHeader) {
	case JobInitiatorAgent:
		return JobInitiatorAgent
	case JobInitiatorSetup:
		return JobInitiatorSetup
	case JobInitiatorDesktop:
		return JobInitiatorDesktop
	}
	if strings.HasPrefix(r.URL.Path, "/api/agent/") {
		return JobInitiatorAgent
	}
	return JobInitiatorDesktop
}

const (
	JobInitiatorHeader  = "X-Cage-Initiator"
	JobInitiatorAgent   = "agent"
	JobInitiatorDesktop = "desktop"
	JobInitiatorSetup   = "setup"
)
