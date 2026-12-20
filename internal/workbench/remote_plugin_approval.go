package workbench

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

type approvalReply struct {
	scope    desktop.Scope
	answered bool
}

type remoteApprovalConn struct {
	stream  io.ReadWriteCloser
	writeMu sync.Mutex
	closed  chan struct{}
	once    sync.Once
	mu      sync.Mutex
	pending map[string]chan approvalReply
}

func newRemoteApprovalConn(stream io.ReadWriteCloser) *remoteApprovalConn {
	return &remoteApprovalConn{
		stream:  stream,
		closed:  make(chan struct{}),
		pending: map[string]chan approvalReply{},
	}
}

func (c *remoteApprovalConn) close() {
	c.once.Do(func() {
		close(c.closed)
		_ = c.stream.Close()
		c.mu.Lock()
		for id, ch := range c.pending {
			close(ch)
			delete(c.pending, id)
		}
		c.mu.Unlock()
	})
}

func (c *remoteApprovalConn) send(frame desktopclient.ApprovalFrame) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if len(data) > desktopclient.RemoteApprovalFrameLimit {
		return errors.New("approval frame too large")
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.closed:
		return io.ErrClosedPipe
	default:
	}
	_, err = c.stream.Write(data)
	return err
}

func (c *remoteApprovalConn) ask(ctx context.Context, prompt desktopclient.RemoteApprovalPrompt) (desktop.Scope, bool) {
	id := randomToken()[:24]
	ch := make(chan approvalReply, 1)
	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		return desktop.Deny, false
	default:
		c.pending[id] = ch
	}
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	timeoutSec := int(desktopclient.HostApprovalWait / time.Second)
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := int(time.Until(deadline).Seconds()); remaining > 0 && remaining < timeoutSec {
			timeoutSec = remaining
		}
	}
	if err := c.send(desktopclient.ApprovalFrame{Type: "ask", ID: id, Prompt: &prompt, TimeoutSec: timeoutSec}); err != nil {
		c.close()
		return desktop.Deny, false
	}

	select {
	case reply, ok := <-ch:
		if !ok {
			return desktop.Deny, false
		}
		return reply.scope, reply.answered
	case <-ctx.Done():
		_ = c.send(desktopclient.ApprovalFrame{Type: "cancel", ID: id})
		return desktop.Deny, false
	case <-c.closed:
		return desktop.Deny, false
	}
}

func (c *remoteApprovalConn) readLoop() {
	defer c.close()
	scanner := bufio.NewScanner(c.stream)
	scanner.Buffer(make([]byte, 4096), desktopclient.RemoteApprovalFrameLimit)
	for scanner.Scan() {
		var frame desktopclient.ApprovalFrame
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			return
		}
		switch frame.Type {
		case "pong":
		case "answer":
			scope, ok := desktopclient.ParseApprovalScope(frame.Scope)
			if !ok {
				scope = desktop.Deny
			}
			c.mu.Lock()
			ch := c.pending[frame.ID]
			delete(c.pending, frame.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- approvalReply{scope: scope, answered: frame.Answered}
			}
		}
	}
}

func (c *remoteApprovalConn) pingLoop(ctx context.Context) {
	ticker := time.NewTicker(desktopclient.RemoteApprovalPingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			c.close()
			return
		case <-c.closed:
			return
		case <-ticker.C:
			if err := c.send(desktopclient.ApprovalFrame{Type: "ping"}); err != nil {
				c.close()
				return
			}
		}
	}
}

// remoteApprovalHub holds the currently attached desktop client approval stream
// on the remote server.
type remoteApprovalHub struct {
	mu     sync.Mutex
	active *remoteApprovalConn
}

func (h *remoteApprovalHub) attach(conn *remoteApprovalConn) {
	h.mu.Lock()
	previous := h.active
	h.active = conn
	h.mu.Unlock()
	if previous != nil && previous != conn {
		previous.close()
	}
}

func (h *remoteApprovalHub) detach(conn *remoteApprovalConn) {
	h.mu.Lock()
	if h.active == conn {
		h.active = nil
	}
	h.mu.Unlock()
}

func (h *remoteApprovalHub) connected() bool {
	h.mu.Lock()
	active := h.active
	h.mu.Unlock()
	if active == nil {
		return false
	}
	select {
	case <-active.closed:
		return false
	default:
		return true
	}
}

func (h *remoteApprovalHub) ask(ctx context.Context, prompt desktopclient.RemoteApprovalPrompt) (desktop.Scope, bool) {
	h.mu.Lock()
	active := h.active
	h.mu.Unlock()
	if active == nil {
		return desktop.Deny, false
	}
	return active.ask(ctx, prompt)
}

func (h *remoteApprovalHub) close() {
	h.mu.Lock()
	active := h.active
	h.active = nil
	h.mu.Unlock()
	if active != nil {
		active.close()
	}
}

// remoteApprovalChannel upgrades an SSH-authenticated desktop client request
// into a bidirectional approval stream for host/guest tool confirmations.
func (s *Server) remoteApprovalChannel(w http.ResponseWriter, r *http.Request) {
	if !s.endpoint().HasRemoteDesktopView(r) {
		http.Error(w, "需要远程桌面客户端身份", http.StatusForbidden)
		return
	}
	if !httpguts.HeaderValuesContainsToken(r.Header["Connection"], "Upgrade") ||
		!strings.EqualFold(r.Header.Get("Upgrade"), desktopclient.RemoteApprovalProtocol) {
		http.Error(w, "需要升级到审批通道", http.StatusUpgradeRequired)
		return
	}
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "无法建立审批通道", http.StatusInternalServerError)
		return
	}
	if _, err := io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+desktopclient.RemoteApprovalProtocol+"\r\n\r\n"); err != nil {
		_ = conn.Close()
		return
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return
	}
	stream := &hijackedStream{ReadWriteCloser: conn, reader: rw.Reader}
	client := newRemoteApprovalConn(stream)
	s.remoteApprovals.attach(client)
	defer func() {
		s.remoteApprovals.detach(client)
		client.close()
	}()
	go client.pingLoop(s.lifetimeContext())
	client.readLoop()
}

type hijackedStream struct {
	io.ReadWriteCloser
	reader *bufio.Reader
}

func (h *hijackedStream) Read(p []byte) (int, error) { return h.reader.Read(p) }

// runRemoteApprovalClient attaches to a remote server's approval channel and
// displays confirmation dialogs on this desktop computer until ctx ends.
func runRemoteApprovalClient(ctx context.Context, session *remotehost.Session, hostName string, ask func(context.Context, string, string) (desktop.Scope, bool)) {
	desktopclient.RunRemoteApprovalClientWithUI(ctx, session, hostName, ask, nil)
}
