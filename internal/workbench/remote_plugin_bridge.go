package workbench

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/http/httpguts"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
)

type hostClientBridgeView struct {
	Name        string                    `json:"name"`
	DisplayName string                    `json:"display_name,omitempty"`
	Tools       []hostbridge.ToolInfo     `json:"tools,omitempty"`
	Skipped     []hostbridge.ProxySkipped `json:"skipped,omitempty"`
}

type bridgeCallReply struct {
	result *mcp.CallToolResult
	err    error
}

type serverBridgeConn struct {
	stream  io.ReadWriteCloser
	writeMu sync.Mutex
	closed  chan struct{}
	once    sync.Once

	mu      sync.Mutex
	pending map[string]chan bridgeCallReply
	plugins []desktopclient.BridgePluginSpec
	views   []hostClientBridgeView
}

func newServerBridgeConn(stream io.ReadWriteCloser) *serverBridgeConn {
	return &serverBridgeConn{
		stream:  stream,
		closed:  make(chan struct{}),
		pending: map[string]chan bridgeCallReply{},
	}
}

func (c *serverBridgeConn) close() {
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

func (c *serverBridgeConn) send(frame desktopclient.BridgeFrame) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if len(data) > desktopclient.RemotePluginBridgeFrameLimit {
		return errors.New("bridge frame exceeds size limit")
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

func (c *serverBridgeConn) callTool(ctx context.Context, name string, args json.RawMessage) (*mcp.CallToolResult, error) {
	id := randomToken()[:24]
	ch := make(chan bridgeCallReply, 1)
	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		return nil, errors.New("the tool is no longer available")
	default:
		c.pending[id] = ch
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if err := c.send(desktopclient.BridgeFrame{Type: "call", ID: id, Tool: name, Arguments: args}); err != nil {
		c.close()
		return nil, errors.New("the tool became unavailable before running")
	}

	timer := time.NewTimer(desktopclient.RemotePluginBridgeCallWait)
	defer timer.Stop()
	select {
	case reply, ok := <-ch:
		if !ok {
			return nil, errors.New("the tool became unavailable while running")
		}
		return reply.result, reply.err
	case <-ctx.Done():
		_ = c.send(desktopclient.BridgeFrame{Type: "cancel", ID: id})
		return nil, ctx.Err()
	case <-timer.C:
		_ = c.send(desktopclient.BridgeFrame{Type: "cancel", ID: id})
		return nil, hostbridge.ErrCallTimedOut
	case <-c.closed:
		return nil, errors.New("the tool became unavailable while running")
	}
}

// serverClientPluginBridge manages the reverse-bridged client plugins attached
// to this server's hostbridge.Bridge.
type serverClientPluginBridge struct {
	mu     sync.Mutex
	active *serverBridgeConn
}

func (b *serverClientPluginBridge) attach(conn *serverBridgeConn) {
	b.mu.Lock()
	previous := b.active
	b.active = conn
	b.mu.Unlock()
	if previous != nil && previous != conn {
		previous.close()
	}
}

func (b *serverClientPluginBridge) detach(conn *serverBridgeConn, bridge *hostbridge.Bridge) {
	b.mu.Lock()
	removed := false
	if b.active == conn {
		b.active = nil
		removed = true
	}
	b.mu.Unlock()
	if removed && bridge != nil {
		bridge.SetEphemeral()
	}
}

func (b *serverClientPluginBridge) close() {
	b.mu.Lock()
	active := b.active
	b.active = nil
	b.mu.Unlock()
	if active != nil {
		active.close()
	}
}

func (b *serverClientPluginBridge) applyToBridge(bridge *hostbridge.Bridge) ([]hostbridge.ToolInfo, []hostbridge.ProxySkipped) {
	b.mu.Lock()
	active := b.active
	b.mu.Unlock()
	if active == nil {
		if bridge != nil {
			bridge.SetEphemeral()
		}
		return nil, nil
	}
	active.mu.Lock()
	specs := slices.Clone(active.plugins)
	active.mu.Unlock()

	var allTools []*mcp.Tool
	toolOwner := map[string]string{}
	for _, spec := range specs {
		for _, tool := range spec.Tools {
			if tool == nil {
				continue
			}
			allTools = append(allTools, tool)
			if _, exists := toolOwner[tool.Name]; !exists {
				toolOwner[tool.Name] = spec.Name
			}
		}
	}
	var taken, takenPrompts map[string]bool
	if bridge != nil {
		taken = bridge.BaseToolNames()
		takenPrompts = bridge.BasePromptNames()
	}
	proxy, err := hostbridge.NewProxyPlugin(allTools, taken, active.callTool)
	if err != nil {
		if bridge != nil {
			bridge.SetEphemeral()
		}
		return nil, []hostbridge.ProxySkipped{{Name: "*", Reason: err.Error()}}
	}
	accepted := proxy.ToolList()
	skipped := proxy.Skipped()

	acceptedByPlugin := map[string][]hostbridge.ToolInfo{}
	for _, item := range accepted {
		owner := toolOwner[item.Name]
		acceptedByPlugin[owner] = append(acceptedByPlugin[owner], item)
	}
	promptGroups := make([]hostbridge.ProxyPromptGroup, 0, len(specs))
	for _, spec := range specs {
		var names []string
		for _, item := range acceptedByPlugin[spec.Name] {
			names = append(names, item.Name)
		}
		promptGroups = append(promptGroups, hostbridge.ProxyPromptGroup{
			Name:        spec.Name,
			DisplayName: spec.DisplayName,
			Tools:       names,
		})
	}
	proxy.SetPluginPrompts(promptGroups, takenPrompts)
	if bridge != nil {
		bridge.SetEphemeral(proxy)
	}
	skippedByPlugin := map[string][]hostbridge.ProxySkipped{}
	for _, item := range skipped {
		owner := toolOwner[item.Name]
		skippedByPlugin[owner] = append(skippedByPlugin[owner], item)
	}
	views := make([]hostClientBridgeView, 0, len(specs))
	for _, spec := range specs {
		views = append(views, hostClientBridgeView{
			Name:        spec.Name,
			DisplayName: spec.DisplayName,
			Tools:       acceptedByPlugin[spec.Name],
			Skipped:     skippedByPlugin[spec.Name],
		})
	}
	active.mu.Lock()
	active.views = views
	active.mu.Unlock()
	return accepted, skipped
}

func (b *serverClientPluginBridge) views() []hostClientBridgeView {
	b.mu.Lock()
	active := b.active
	b.mu.Unlock()
	if active == nil {
		return nil
	}
	active.mu.Lock()
	defer active.mu.Unlock()
	return slices.Clone(active.views)
}

func (s *Server) reattachClientPluginBridge(bridge *hostbridge.Bridge) {
	if bridge == nil {
		return
	}
	s.clientBridge.applyToBridge(bridge)
}

// remoteClientPluginBridge accepts an SSH-authenticated desktop client upgrade
// that exposes selected client-side host plugins to the remote Claude bridge.
func (s *Server) remoteClientPluginBridge(w http.ResponseWriter, r *http.Request) {
	if !s.endpoint().HasRemoteDesktopView(r) {
		http.Error(w, "需要远程桌面客户端身份", http.StatusForbidden)
		return
	}
	if !httpguts.HeaderValuesContainsToken(r.Header["Connection"], "Upgrade") ||
		!strings.EqualFold(r.Header.Get("Upgrade"), desktopclient.RemotePluginBridgeProtocol) {
		http.Error(w, "需要升级到反向插件通道", http.StatusUpgradeRequired)
		return
	}
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "无法建立反向插件通道", http.StatusInternalServerError)
		return
	}
	if _, err := io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+desktopclient.RemotePluginBridgeProtocol+"\r\n\r\n"); err != nil {
		_ = conn.Close()
		return
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return
	}
	stream := &hijackedStream{ReadWriteCloser: conn, reader: rw.Reader}
	client := newServerBridgeConn(stream)
	s.clientBridge.attach(client)
	defer func() {
		s.mu.Lock()
		var bridge *hostbridge.Bridge
		if s.hostTools != nil {
			bridge = s.hostTools.bridge
		}
		s.mu.Unlock()
		s.clientBridge.detach(client, bridge)
		client.close()
	}()

	go func() {
		ticker := time.NewTicker(desktopclient.RemotePluginBridgePingEvery)
		defer ticker.Stop()
		for {
			select {
			case <-s.lifetimeContext().Done():
				client.close()
				return
			case <-client.closed:
				return
			case <-ticker.C:
				if err := client.send(desktopclient.BridgeFrame{Type: "ping"}); err != nil {
					client.close()
					return
				}
			}
		}
	}()

	scanner := bufio.NewScanner(client.stream)
	scanner.Buffer(make([]byte, 8192), desktopclient.RemotePluginBridgeFrameLimit)
	for scanner.Scan() {
		var frame desktopclient.BridgeFrame
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			return
		}
		switch frame.Type {
		case "pong":
		case "register":
			client.mu.Lock()
			client.plugins = frame.Plugins
			client.mu.Unlock()
			s.mu.Lock()
			var bridge *hostbridge.Bridge
			if s.hostTools != nil {
				bridge = s.hostTools.bridge
			}
			s.mu.Unlock()
			accepted, skipped := s.clientBridge.applyToBridge(bridge)
			if err := client.send(desktopclient.BridgeFrame{Type: "registered", Accepted: accepted, Skipped: skipped}); err != nil {
				return
			}
		case "result":
			client.mu.Lock()
			ch := client.pending[frame.ID]
			delete(client.pending, frame.ID)
			client.mu.Unlock()
			if ch != nil {
				var err error
				if frame.Error != "" {
					err = errors.New(frame.Error)
				}
				ch <- bridgeCallReply{result: frame.Result, err: err}
			}
		}
	}
}

// --- Client-side reverse bridge manager ---
