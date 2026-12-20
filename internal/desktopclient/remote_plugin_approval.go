package desktopclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

const (
	RemoteApprovalProtocol   = "cage-approval-v1"
	RemoteApprovalFrameLimit = 64 << 10
	RemoteApprovalPingEvery  = 20 * time.Second
)

// remoteApprovalPrompt carries structured call facts from the remote server to
// the connected desktop client. The client validates all strings locally and
// formats its own dialog wording with its locally stored host name.
type RemoteApprovalPrompt struct {
	Kind         string `json:"kind"` // "command" or "tool"
	Plugin       string `json:"plugin,omitempty"`
	Tool         string `json:"tool,omitempty"`
	Project      string `json:"project,omitempty"`
	Dir          string `json:"dir,omitempty"`
	Shell        string `json:"shell,omitempty"`
	Command      string `json:"command,omitempty"`
	Arguments    string `json:"arguments,omitempty"`
	FromView     bool   `json:"from_view,omitempty"`
	ProjectGrant bool   `json:"project_grant,omitempty"`
	ForceAsk     bool   `json:"force_ask,omitempty"`
}

type ApprovalFrame struct {
	Type       string                `json:"type"`
	ID         string                `json:"id,omitempty"`
	Prompt     *RemoteApprovalPrompt `json:"prompt,omitempty"`
	TimeoutSec int                   `json:"timeout_sec,omitempty"`
	Scope      string                `json:"scope,omitempty"`
	Answered   bool                  `json:"answered,omitempty"`
}

func ParseApprovalScope(value string) (desktop.Scope, bool) {
	switch value {
	case "deny":
		return desktop.Deny, true
	case "once":
		return desktop.Once, true
	case "always":
		return desktop.Always, true
	default:
		return desktop.Deny, false
	}
}

func formatApprovalScope(scope desktop.Scope) string {
	switch scope {
	case desktop.Once:
		return "once"
	case desktop.Always:
		return "always"
	default:
		return "deny"
	}
}

// validateRemoteApprovalPrompt re-validates every string on the client side
// before displaying a native OS confirmation dialog.
func ValidateRemoteApprovalPrompt(p RemoteApprovalPrompt) error {
	check := func(s string, maxLen int) error {
		if len(s) > maxLen {
			return errors.New("approval prompt exceeds length limit")
		}
		if strings.ContainsFunc(s, func(r rune) bool {
			return (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r)
		}) {
			return errors.New("approval prompt contains control or invisible characters")
		}
		return nil
	}
	switch p.Kind {
	case "command":
		if strings.TrimSpace(p.Command) == "" || strings.TrimSpace(p.Dir) == "" {
			return errors.New("command approval prompt is incomplete")
		}
		if err := check(p.Command, HostApprovalCommandMax); err != nil {
			return err
		}
		if err := check(p.Dir, 1024); err != nil {
			return err
		}
		if err := check(p.Shell, 32); err != nil {
			return err
		}
		return check(p.Project, 1024)
	case "tool":
		if strings.TrimSpace(p.Plugin) == "" || strings.TrimSpace(p.Tool) == "" {
			return errors.New("tool approval prompt is incomplete")
		}
		if err := check(p.Plugin, 80); err != nil {
			return err
		}
		if err := check(p.Tool, 200); err != nil {
			return err
		}
		return check(p.Arguments, HostApprovalCommandMax)
	default:
		return errors.New("unknown approval prompt kind")
	}
}

// formatRemoteApprovalDialog builds localized native dialog wording locally on
// the client, explicitly naming the remote host so a compromised remote server
// cannot spoof local-machine wording.
func formatRemoteApprovalDialog(hostName string, p RemoteApprovalPrompt) (title, msg string) {
	label := strings.TrimSpace(hostName)
	if label == "" {
		label = "远程主机"
	}
	if p.Kind == "command" {
		projectLine := ""
		if strings.TrimSpace(p.Project) != "" {
			project := filepath.Base(p.Project)
			if project == "" || project == "." || project == string(filepath.Separator) {
				project = p.Project
			}
			projectLine = "\n项目「" + project + "」"
		}
		shellLine := ""
		if p.Shell != "" {
			shellLine = "\nShell　" + p.Shell
		}
		return fmt.Sprintf("允许在远程主机「%s」上运行命令？", label),
			"远程主机　" + label + projectLine + "\n目录　" + p.Dir + shellLine + "\n\n" + p.Command +
				"\n\n命令将以远程主机的系统账户权限在该服务器上运行。「始终允许」会记住远程主机上的授权，以后运行命令不再询问；可在插件页随时撤销。"
	}
	title = fmt.Sprintf("允许远程主机「%s」上的 Claude 使用插件？", label)
	source := ""
	if p.FromView {
		title = fmt.Sprintf("允许远程主机「%s」上的插件页面使用工具？", label)
		source = "\n来源　插件自己的页面"
	}
	return title, "远程主机　" + label + "\n插件「" + p.Plugin + "」\n工具　" + p.Tool + source + "\n\n" + p.Arguments +
		"\n\n插件将在远程主机上运行。「始终允许」会记住远程主机上对该插件的授权，以后不再询问；可在插件页随时撤销。"
}

func remoteApprovalUIRequest(hostName string, p RemoteApprovalPrompt) UIApprovalRequest {
	label := strings.TrimSpace(hostName)
	if label == "" {
		label = "远程主机"
	}
	req := UIApprovalRequest{
		Kind:      p.Kind,
		Target:    "remote",
		HostName:  label,
		Plugin:    p.Plugin,
		Tool:      p.Tool,
		Project:   p.Project,
		Dir:       p.Dir,
		Shell:     p.Shell,
		Command:   p.Command,
		Arguments: p.Arguments,
		FromView:  p.FromView,
		ForceAsk:  p.ForceAsk,
	}
	if p.Kind == "command" {
		req.ProjectName = approvalProjectName(p.Project)
		req.ProjectGrant = p.ProjectGrant
		req.Permissions = HostCommandsPermissions
		if p.ProjectGrant {
			req.Permissions = []string{"commands"}
		}
	}
	return req
}

func RunRemoteApprovalClientWithUI(ctx context.Context, session *remotehost.Session, hostName string, ask func(context.Context, string, string) (desktop.Scope, bool), uiAsk func(context.Context, UIApprovalRequest) (desktop.Scope, bool)) {
	if ask == nil {
		ask = desktop.AskScope
	}
	backoff := 500 * time.Millisecond
	for {
		if ctx.Err() != nil || session.Context.Err() != nil {
			return
		}
		err := serveRemoteApprovalOnce(ctx, session, hostName, ask, uiAsk)
		if ctx.Err() != nil || session.Context.Err() != nil {
			return
		}
		if err != nil {
			diagnostics.Log("info", "host-tools", "remote approval channel ended: "+err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-session.Context.Done():
			return
		case <-time.After(backoff):
			if backoff < 5*time.Second {
				backoff *= 2
			}
		}
	}
}

func serveRemoteApprovalOnce(ctx context.Context, session *remotehost.Session, hostName string, ask func(context.Context, string, string) (desktop.Scope, bool), uiAsk func(context.Context, UIApprovalRequest) (desktop.Scope, bool)) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopSession := context.AfterFunc(session.Context, cancel)
	defer stopSession()

	req, err := http.NewRequestWithContext(runCtx, http.MethodPost, session.Origin+"/api/host-tools/approvals/channel", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", RemoteApprovalProtocol)
	res, err := session.Transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusLocked || res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusForbidden {
		// Remote account is locked or older server does not support approvals yet.
		return fmt.Errorf("status %d", res.StatusCode)
	}
	stream, ok := res.Body.(io.ReadWriteCloser)
	if res.StatusCode != http.StatusSwitchingProtocols || !ok || !strings.EqualFold(res.Header.Get("Upgrade"), RemoteApprovalProtocol) {
		return fmt.Errorf("unexpected upgrade response %d", res.StatusCode)
	}
	stopStream := context.AfterFunc(runCtx, func() { _ = stream.Close() })
	defer stopStream()

	var writeMu sync.Mutex
	send := func(frame ApprovalFrame) error {
		data, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		data = append(data, '\n')
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err = stream.Write(data)
		return err
	}

	var dialogMu sync.Mutex
	var cancelsMu sync.Mutex
	cancels := map[string]context.CancelFunc{}
	defer func() {
		cancelsMu.Lock()
		for _, fn := range cancels {
			fn()
		}
		cancelsMu.Unlock()
	}()

	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 4096), RemoteApprovalFrameLimit)
	for scanner.Scan() {
		var frame ApprovalFrame
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			return err
		}
		switch frame.Type {
		case "ping":
			if err := send(ApprovalFrame{Type: "pong"}); err != nil {
				return err
			}
		case "cancel":
			cancelsMu.Lock()
			fn := cancels[frame.ID]
			delete(cancels, frame.ID)
			cancelsMu.Unlock()
			if fn != nil {
				fn()
			}
		case "ask":
			if frame.ID == "" || frame.Prompt == nil {
				continue
			}
			prompt := *frame.Prompt
			if err := ValidateRemoteApprovalPrompt(prompt); err != nil {
				_ = send(ApprovalFrame{Type: "answer", ID: frame.ID, Scope: "deny", Answered: true})
				continue
			}
			wait := HostApprovalWait
			if frame.TimeoutSec > 0 && time.Duration(frame.TimeoutSec)*time.Second < wait {
				wait = time.Duration(frame.TimeoutSec) * time.Second
			}
			askCtx, askCancel := context.WithTimeout(runCtx, wait)
			cancelsMu.Lock()
			cancels[frame.ID] = askCancel
			cancelsMu.Unlock()

			id := frame.ID
			go func() {
				defer func() {
					askCancel()
					cancelsMu.Lock()
					delete(cancels, id)
					cancelsMu.Unlock()
				}()
				dialogMu.Lock()
				defer dialogMu.Unlock()
				if askCtx.Err() != nil {
					_ = send(ApprovalFrame{Type: "answer", ID: id, Scope: "deny", Answered: false})
					return
				}
				var scope desktop.Scope
				var answered bool
				if uiAsk != nil {
					scope, answered = uiAsk(askCtx, remoteApprovalUIRequest(hostName, prompt))
				}
				if !answered {
					title, msg := formatRemoteApprovalDialog(hostName, prompt)
					scope, answered = ask(askCtx, title, msg)
				}
				_ = send(ApprovalFrame{Type: "answer", ID: id, Scope: formatApprovalScope(scope), Answered: answered})
			}()
		}
	}
	return scanner.Err()
}
