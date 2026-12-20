package desktopclient

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
)

const (
	HostApprovalWait       = 2 * time.Minute
	HostApprovalCommandMax = 4000
)

var HostCommandsPermissions = []string{"commands", "files"}

// hostApprovals asks the user before each command Claude runs on this
// computer and each call to a plugin's tool. "Always" is remembered in
// grants, for the built-in commands plugin, a legacy project grant, or one
// external plugin, until the user takes it back.
type HostApprovals struct {
	CheckProject func(string) error
	Ask          func(ctx context.Context, title, msg string) (desktop.Scope, bool)
	UIAsk        func(ctx context.Context, req UIApprovalRequest) (desktop.Scope, bool)
	RemoteAsk    func(ctx context.Context, prompt RemoteApprovalPrompt) (desktop.Scope, bool)
	// allowAnyDir enables computer-wide commands/files grants under
	// plugin:commands instead of scoping grants per project.
	AllowAnyDir bool
	// grants is nil where nothing is remembered beyond this start.
	Grants *HostGrants
	// permissions are those each loaded plugin declares.
	Permissions map[string][]string
	// unasked are the plugins whose tools need no approval.
	Unasked map[string]bool
	// neverAlways lists "plugin/tool" keys that must always be confirmed per
	// call even when the plugin itself has an "always allow" grant.
	NeverAlways map[string]bool
	// dialog keeps one question on screen at a time.
	dialog  sync.Mutex
	mu      sync.Mutex
	allowed map[string]bool
}

func NewHostApprovals() *HostApprovals {
	return &HostApprovals{Ask: desktop.AskScope, allowed: map[string]bool{}, Unasked: map[string]bool{}, NeverAlways: map[string]bool{}}
}

func (a *HostApprovals) Approve(ctx context.Context, request hostbridge.CommandRequest) error {
	if !a.AllowAnyDir && a.CheckProject != nil {
		if err := a.CheckProject(request.Project); err != nil {
			return err
		}
	}
	// If already granted (whole commands plugin or legacy project grant), skip
	// the dialog-displayability limit so long scripts or agent prompts run.
	if a.AlwaysAllowed(HostGrantPlugin+HostCommandsPlugin, HostCommandsPermissions) ||
		(request.Project != "" && a.AlwaysAllowed(HostGrantProject+request.Project, []string{"commands"})) {
		if strings.ContainsRune(request.Command, '\x00') || strings.ContainsRune(request.Stdin, '\x00') {
			return UnshowableRequest("the request contains NUL bytes and was not run")
		}
		if !a.AllowAnyDir && a.CheckProject != nil {
			return a.CheckProject(request.Project)
		}
		return nil
	}
	grantKey := HostGrantPlugin + HostCommandsPlugin
	grantPerms := HostCommandsPermissions
	if !a.AllowAnyDir && request.Project != "" {
		grantKey = HostGrantProject + request.Project
		grantPerms = []string{"commands"}
	}
	options := ""
	if len(request.Env) != 0 || request.Background || request.TimeoutSeconds > 0 {
		fields := struct {
			Env            map[string]string `json:"env,omitempty"`
			Background     bool              `json:"background,omitempty"`
			TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
		}{request.Env, request.Background, request.TimeoutSeconds}
		encoded, err := json.MarshalIndent(fields, "", "  ")
		if err != nil {
			return err
		}
		options = string(encoded)
	}
	prompt := RemoteApprovalPrompt{
		Kind:         "command",
		Project:      request.Project,
		Dir:          request.Dir,
		Shell:        request.Shell,
		Command:      hostCommandApprovalText(request, options),
		ProjectGrant: grantKey != HostGrantPlugin+HostCommandsPlugin,
	}
	uiReq := UIApprovalRequest{
		ProjectGrant: prompt.ProjectGrant,
		Stdin:        request.Stdin,
		Options:      options,
		Kind:         "command",
		Target:       "local",
		Project:      request.Project,
		ProjectName:  approvalProjectName(request.Project),
		Dir:          request.Dir,
		Shell:        request.Shell,
		Command:      request.Command,
		Permissions:  grantPerms,
	}
	shown := prompt.Command + request.Dir + request.Shell + request.Project
	length := len(prompt.Command)
	err := a.decideWithRequest(ctx, grantKey, grantPerms, shown, length,
		"允许 Claude 在这台电脑上运行命令？", hostApprovalMessage(request, prompt.Command, a.AllowAnyDir), prompt, uiReq, false)
	if err == nil && !a.AllowAnyDir && a.CheckProject != nil {
		return a.CheckProject(request.Project)
	}
	return err
}

func (a *HostApprovals) ApproveFile(ctx context.Context, request hostbridge.FileRequest) error {
	if a.AlwaysAllowed(HostGrantPlugin+HostCommandsPlugin, HostCommandsPermissions) {
		return nil
	}
	prompt := RemoteApprovalPrompt{
		Kind:      "tool",
		Plugin:    HostCommandsPlugin,
		Tool:      request.Tool,
		Arguments: request.Summary,
	}
	uiReq := UIApprovalRequest{
		Kind:        "tool",
		Target:      "local",
		Plugin:      HostCommandsPlugin,
		Tool:        request.Tool,
		Arguments:   request.Summary,
		Permissions: HostCommandsPermissions,
	}
	action := "允许 Claude 读取这台电脑上的文件？"
	if request.Write {
		action = "允许 Claude 修改这台电脑上的文件？"
	}
	footer := "\n\n「始终允许」会记住对主机模式插件（命令与本地文件）的授权，以后不再询问；可以在插件页随时撤销。"
	return a.decideWithRequest(ctx, HostGrantPlugin+HostCommandsPlugin, HostCommandsPermissions, request.Summary, len(request.Summary),
		action,
		"工具　"+request.Tool+"\n路径　"+request.Path+"\n\n"+request.Summary+footer, prompt, uiReq, false)
}

// approveTool asks about one call to a plugin's tool. "Always" covers that
// plugin for as long as it declares no further permission.
func (a *HostApprovals) ApproveTool(ctx context.Context, request hostbridge.ToolRequest) error {
	if a.Unasked[request.Plugin] {
		return nil
	}
	forceAsk := a.NeverAlways[request.Plugin+"/"+request.Tool]
	title, source := "允许 Claude 使用这台电脑上的插件？", ""
	if request.FromView {
		title, source = "允许插件页面使用它的工具？", "\n来源　插件自己的页面"
	}
	prompt := RemoteApprovalPrompt{
		Kind:      "tool",
		Plugin:    request.Plugin,
		Tool:      request.Tool,
		Arguments: request.Arguments,
		FromView:  request.FromView,
		ForceAsk:  forceAsk,
	}
	uiReq := UIApprovalRequest{
		Kind:        "tool",
		Target:      "local",
		Plugin:      request.Plugin,
		Tool:        request.Tool,
		Arguments:   request.Arguments,
		Permissions: a.Permissions[request.Plugin],
		FromView:    request.FromView,
		ForceAsk:    forceAsk,
	}
	footer := "\n\n插件以你的用户权限运行。「始终允许」会记住对该插件的授权，以后不再询问；可以在插件页随时撤销。"
	if forceAsk {
		footer = "\n\n此敏感控制操作不支持始终允许，每次执行均需由你确认。"
	}
	return a.decideWithRequest(ctx, HostGrantPlugin+request.Plugin, a.Permissions[request.Plugin], request.Arguments, len(request.Arguments),
		title,
		"插件「"+request.Plugin+"」\n工具　"+request.Tool+source+"\n\n"+request.Arguments+footer, prompt, uiReq, forceAsk)
}

func approvalProjectName(project string) string {
	name := filepath.Base(project)
	if name == "" || name == "." || name == string(filepath.Separator) {
		return project
	}
	return name
}

// unshowableRequest is a request refused before anyone is asked, because the
// dialog could not show it in full.
type UnshowableRequest string

func (e UnshowableRequest) Error() string { return string(e) }

// decide asks unless key was already allowed. shown is the text the user
// must be able to read in full to judge the request.
func (a *HostApprovals) decide(ctx context.Context, key string, permissions []string, shown string, length int, title, message string, prompt RemoteApprovalPrompt) error {
	return a.decideWithOptions(ctx, key, permissions, shown, length, title, message, prompt, false)
}

func (a *HostApprovals) decideWithOptions(ctx context.Context, key string, permissions []string, shown string, length int, title, message string, prompt RemoteApprovalPrompt, forceAsk bool) error {
	return a.decideWithRequest(ctx, key, permissions, shown, length, title, message, prompt, UIApprovalRequest{}, forceAsk)
}

func (a *HostApprovals) decideWithRequest(ctx context.Context, key string, permissions []string, shown string, length int, title, message string, prompt RemoteApprovalPrompt, uiReq UIApprovalRequest, forceAsk bool) error {
	// A request the dialog cannot show faithfully is one the user cannot
	// judge: control and invisible format characters can hide part of it.
	if strings.ContainsFunc(shown, func(r rune) bool {
		return (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r)
	}) {
		return UnshowableRequest("the request contains control or invisible characters and was not run")
	}
	if length > HostApprovalCommandMax {
		return UnshowableRequest("the request is too long to show for approval and was not run; put long content in a file")
	}
	if !forceAsk && a.AlwaysAllowed(key, permissions) {
		return nil
	}
	a.dialog.Lock()
	defer a.dialog.Unlock()
	// Another call may have been answered for good while this one waited.
	if !forceAsk && a.AlwaysAllowed(key, permissions) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, HostApprovalWait)
	defer cancel()
	var scope desktop.Scope
	var answered bool
	if a.RemoteAsk != nil {
		scope, answered = a.RemoteAsk(ctx, prompt)
	}
	if !answered && a.UIAsk != nil && uiReq.Kind != "" {
		scope, answered = a.UIAsk(ctx, uiReq)
	}
	if !answered && a.Ask != nil {
		scope, answered = a.Ask(ctx, title, message)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch {
	case !answered:
		return errors.New("no approval dialog could be shown on the user's computer, so nothing was run")
	case scope == desktop.Always:
		if !forceAsk {
			// Kept for this start even if it cannot be written down.
			a.mu.Lock()
			a.allowed[key] = true
			a.mu.Unlock()
			if a.Grants != nil {
				_ = a.Grants.Grant(key, permissions)
			}
		}
	case scope != desktop.Once:
		return errors.New("the user did not approve this request, so nothing was run")
	}
	return nil
}

func (a *HostApprovals) AlwaysAllowed(key string, permissions []string) bool {
	a.mu.Lock()
	allowed := a.allowed[key]
	a.mu.Unlock()
	return allowed || a.Grants != nil && a.Grants.Allowed(key, permissions)
}

// The remote protocol's command field is the complete display text, including
// stdin, so previous desktop clients can show everything before approval.
func hostCommandApprovalText(request hostbridge.CommandRequest, options string) string {
	body := request.Command
	if request.Stdin != "" {
		body += "\n\n标准输入\n" + request.Stdin
	}
	if options != "" {
		body += "\n\n运行选项\n" + options
	}
	return body
}

func hostApprovalMessage(request hostbridge.CommandRequest, body string, computerWide bool) string {
	var header strings.Builder
	if request.Project != "" {
		header.WriteString("项目「" + filepath.Base(request.Project) + "」\n")
	}
	header.WriteString("目录　" + request.Dir)
	if request.Shell != "" {
		header.WriteString("\nShell　" + request.Shell)
	}
	footer := "\n\n命令以你的用户权限运行，可以访问这台电脑上的任何内容。「始终允许」会记住对该项目的授权，以后在这个项目里运行命令不再询问；可以在插件页随时撤销。"
	if computerWide || request.Project == "" {
		footer = "\n\n命令以你的用户权限运行，可以访问这台电脑上的任何内容。「始终允许」会记住对主机模式插件（命令与本地文件）的授权，以后不再询问；可以在插件页随时撤销。"
	}
	return header.String() + "\n\n" + body + footer
}
