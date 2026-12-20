package workbench

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

type stalledStatusResponse struct {
	*httptest.ResponseRecorder
	started, resume chan struct{}
}

func (w *stalledStatusResponse) Write(data []byte) (int, error) {
	close(w.started)
	<-w.resume
	return w.ResponseRecorder.Write(data)
}

func TestSlowStatusReaderDoesNotBlockRuntimeStatus(t *testing.T) {
	s := testServer(t)
	s.ready = true
	slow := &stalledStatusResponse{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.status(slow, httptest.NewRequest("GET", "/api/status", nil))
	}()
	defer func() { close(slow.resume); <-done }()
	select {
	case <-slow.started:
	case <-done:
		t.Fatal("status did not write a response")
	}
	reply := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		s.status(w, httptest.NewRequest("GET", "/api/status?view=runtime", nil))
		reply <- w
	}()
	select {
	case w := <-reply:
		var state hostCLIStatus
		if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil || !state.Ready {
			t.Fatalf("missing runtime status: %s", w.Body.String())
		}
	case <-time.After(time.Second):
		t.Fatal("runtime request blocked behind another window's status response")
	}
}

func TestStatusReportsPausedAndClosedNetwork(t *testing.T) {
	s, _ := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	read := func() (paused, open bool) {
		t.Helper()
		response := httptest.NewRecorder()
		s.status(response, httptest.NewRequest("GET", "/api/status", nil))
		var status struct {
			Paused *bool `json:"network_paused"`
			Open   *bool `json:"network_open"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || status.Paused == nil || status.Open == nil {
			t.Fatalf("status lacks network fields: %s", response.Body.String())
		}
		return *status.Paused, *status.Open
	}
	if paused, open := read(); paused || !open {
		t.Fatalf("granted gate: paused=%v open=%v", paused, open)
	}
	s.networkPaused = true
	if paused, open := read(); !paused || open {
		t.Fatalf("paused network: paused=%v open=%v", paused, open)
	}
	s.networkPaused = false
	s.proxyNetworkLost = true
	if paused, open := read(); paused || open {
		t.Fatalf("lost proxy network: paused=%v open=%v", paused, open)
	}
	s.proxyNetworkLost = false
	s.safety.Gate = nil
	if _, open := read(); open {
		t.Fatal("missing gate reported open")
	}
}
