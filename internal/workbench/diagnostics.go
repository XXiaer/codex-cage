package workbench

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func (s *Server) diagnosticStatus(w http.ResponseWriter, r *http.Request) {
	info, err := diagnostics.New(s.profile).Info()
	if err != nil {
		requestError(w, errors.New("无法读取诊断日志，请检查本机存储权限和剩余空间"))
		return
	}
	jsonReply(w, info)
}

func (s *Server) diagnosticExport(w http.ResponseWriter, r *http.Request) {
	if !s.clientState.DiagnosticMu.TryLock() {
		http.Error(w, "正在导出另一份诊断包，请稍候", 409)
		return
	}
	defer s.clientState.DiagnosticMu.Unlock()
	guestState := "environment unavailable"
	var guest []byte
	if s.storageRecoveryStatus().Required {
		guestState = "environment storage recovery pending"
	} else if s.vmRunning() {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		var err error
		guest, err = s.guest(ctx, `sudo python3 - <<'CAGE_DIAGNOSTIC_JOURNAL'
import subprocess, sys
# Services log to their own namespace; earlier versions used a former name
# whose entries remain readable until they expire.
data = b''
for namespace in ('cage', 'services'):
    result = subprocess.run(['journalctl','--namespace='+namespace,'--no-pager','-o','short-iso','-n','150','--since','14 days ago'], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=5)
    if result.returncode == 0:
        data += result.stdout
if len(data) > 49152:
    data = data[-49152:]
    data = data.partition(b'\n')[2]
sys.stdout.buffer.write(data)
CAGE_DIAGNOSTIC_JOURNAL`)
		if err != nil {
			guest = nil
			guestState = "guest collection failed"
		} else {
			guestState = "collected recent service lines (max 48 KiB)"
		}
	}
	var bundle bytes.Buffer
	if err := diagnostics.New(s.profile).Export(&bundle, version.Version, guest, guestState); err != nil {
		requestError(w, errors.New("诊断包生成失败，请检查存储权限和剩余空间"))
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="cage-diagnostics.zip"`)
	_, _ = w.Write(bundle.Bytes())
}

// Preserve streaming and WebSocket behavior while observing error statuses.
type diagnosticResponse struct {
	http.ResponseWriter
	status int
}

func (w *diagnosticResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *diagnosticResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *diagnosticResponse) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	return w.ResponseWriter.Write(b)
}
func (w *diagnosticResponse) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }
func (w *diagnosticResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}
