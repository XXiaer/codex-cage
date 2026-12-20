package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/controlapi"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

type Reply struct {
	Protocol int                       `json:"protocol"`
	Version  string                    `json:"version"`
	Profile  string                    `json:"config_path,omitempty"`
	Status   string                    `json:"status"`
	Data     any                       `json:"data,omitempty"`
	Error    *desktopclient.AgentError `json:"error,omitempty"`
}

// A shell may leave its heredoc open at EOF. Inspect the current offset
// without consuming input. If the offset is unknown, keep rejecting nonempty files.
func pendingFileInput(f *os.File, size int64) bool {
	if size == 0 {
		return false
	}
	offset, err := f.Seek(0, io.SeekCurrent)
	return err != nil || offset < size
}

// Workload is implemented only by the full application. A nil workload
// connects exclusively to the lightweight client's own listener.
type Workload interface {
	Init(path string) (any, error)
	Start(context.Context, string) error
	Inspect(context.Context) any
	Doctor(context.Context, string) map[string]any
}

func ClientMain(args []string, stdin io.Reader, stdout io.Writer) int {
	return Run(args, stdin, stdout, nil)
}

func Run(args []string, stdin io.Reader, stdout io.Writer, workload Workload) int {
	clientOnly := workload == nil
	reply := Reply{Protocol: desktopclient.AgentProtocol, Version: version.Version, Status: "completed"}
	finish := func(data any, err error) int {
		reply.Data = data
		code := 0
		if err != nil {
			reply.Status = "error"
			code = 1
			var ae *desktopclient.AgentError
			if errors.As(err, &ae) {
				reply.Error = ae
			} else {
				reply.Error = &desktopclient.AgentError{Code: "operation_failed", Message: "Cage could not complete the operation. Inspect diagnostics.", NextAction: "doctor"}
			}
			if reply.Error.Code == "invalid_input" || reply.Error.Code == "unknown_operation" {
				code = 2
			}
			if reply.Error.Code == "account_locked" || reply.Error.Code == "account_missing" || reply.Error.Code == "user_action_required" {
				code = 3
			}
			if reply.Error.Code == "wait_timeout" {
				code = 4
			}
		}
		if json.NewEncoder(stdout).Encode(reply) != nil {
			return 1
		}
		return code
	}
	bad := func(message string) int {
		return finish(nil, &desktopclient.AgentError{Code: "invalid_input", Message: message, NextAction: "capabilities"})
	}
	command := "capabilities"
	if len(args) > 0 {
		command = args[0]
		args = args[1:]
	}
	operand := ""
	if command == "call" || command == "job" || command == "request" || command == "socket" {
		if len(args) == 0 {
			return bad("call needs NAME; job needs ID; request needs METHOD /api/PATH; socket needs /api/PATH.")
		}
		operand, args = args[0], args[1:]
	}
	requestPath := ""
	if command == "request" {
		if len(args) == 0 {
			return bad("request needs METHOD /api/PATH")
		}
		requestPath, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet("cage agent", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", os.Getenv(host.ConfigEnv), "")
	input := flags.String("input", "", "")
	output := flags.String("output", "", "")
	wait := flags.Duration("wait", 0, "")
	defaultScope := "local"
	if clientOnly {
		defaultScope = "client"
	}
	scope := flags.String("scope", defaultScope, "")
	connection := flags.String("connection", "", "")
	contentType := flags.String("content-type", "application/json", "")
	_ = flags.Bool("json", true, "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return bad("Usage: cage agent capabilities|doctor|init|service.start|host.inspect|call NAME|request METHOD /api/PATH|socket /api/PATH|routes|job ID|diagnostics [--config PATH] [--input -|FILE] [--wait 5m] [--output PATH]")
	}
	if *wait < 0 || *wait > 24*time.Hour {
		return bad("--wait must be between 0 and 24h.")
	}
	if *scope != "local" && *scope != "client" && *scope != "desktop" && *scope != "selected" {
		return bad("scope must be local, client, desktop or selected")
	}
	target := desktopclient.AgentTarget{Scope: *scope, Connection: *connection}
	if clientOnly {
		switch *scope {
		case "client":
		case "selected":
			if *connection == "" {
				return bad("selected scope requires --connection from client.context.")
			}
			// Stay on this listener even if the full desktop is open.
			target.Scope = "client"
		default:
			return bad("Use client scope for remote connections or selected with --connection for a remote workload.")
		}
	}
	if command != "call" && command != "request" && command != "socket" && command != "job" && command != "routes" && command != "doctor" && command != "diagnostics" && (*scope != defaultScope || *connection != "") {
		return bad("scope and connection apply to call, request, socket, job, routes, doctor and diagnostics")
	}
	if *input != "" && command != "call" && command != "request" {
		return bad("--input is valid only for call and request.")
	}
	if *output != "" && command != "diagnostics" && command != "request" {
		return bad("--output is valid only for diagnostics and request.")
	}
	if *wait != 0 && command != "call" && command != "job" {
		return bad("--wait is valid only for call and job.")
	}
	if *config == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return finish(nil, err)
		}
		*config = filepath.Join(home, ".claude-cage", "config.json")
		if clientOnly {
			*config = filepath.Join(home, ".claude-cage", "client", "config.json")
		}
	}
	path, err := filepath.Abs(*config)
	if err != nil {
		return finish(nil, err)
	}
	reply.Profile = path
	// Report only the flag and reason. Raw paths may contain credentials
	// when a caller accidentally passes a JSON object instead of a file.
	if *output != "" || command == "diagnostics" {
		if !filepath.IsAbs(*output) {
			return bad("--output requires an absolute new file path.")
		}
		parent, err := os.Stat(filepath.Dir(*output))
		if err != nil {
			return bad(localFileError("--output parent", err))
		}
		if !parent.IsDir() {
			return bad("--output parent is not a directory.")
		}
		if _, err := os.Lstat(*output); err == nil {
			return bad("Choose a new --output path; existing files are preserved.")
		} else if !os.IsNotExist(err) {
			return bad(localFileError("--output", err))
		}
	}
	var reader io.Reader
	if *input == "-" {
		reader = stdin
	} else if *input != "" {
		f, err := os.Open(*input)
		if err != nil {
			return bad(localFileError("--input", err))
		}
		defer f.Close()
		if info, err := f.Stat(); err != nil {
			return bad(localFileError("--input", err))
		} else if info.IsDir() {
			return bad("--input is a directory. Choose a file.")
		}
		reader = f
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch command {
	case "routes":
		response, err := desktopclient.AgentRequest(ctx, path, target, "GET", "/api/agent/routes", nil, "", "")
		return finish(response.Data, err)
	case "help", "--help", "capabilities":
		scopeHelp := "local: owning workload; desktop: client configuration; selected: explicit desktop connection generation; client: lightweight client listener"
		nativeHelp := "call native.submit --scope desktop; request GET /api/agent/native/ID --scope desktop; use the same native action and connection_id as the open window"
		if clientOnly {
			scopeHelp = "client: lightweight client listener. Use --scope selected --connection with the ID from client.context for a remote workload. init prepares only the client directory."
			nativeHelp = "Use native.submit and /api/agent/native/ID on the client listener with the open window's connection_id."
		}
		data := map[string]any{
			"platform": runtime.GOOS, "arch": runtime.GOARCH,
			"commands":      []string{"capabilities", "doctor", "init", "service.start", "host.inspect", "call NAME", "request METHOD /api/PATH", "socket /api/PATH", "routes", "job ID", "diagnostics"},
			"operations":    target.Operations(),
			"call":          "call NAME accepts only names listed in operations; the other commands run directly as cage agent COMMAND",
			"routes":        "agent routes reads the actual registered routes from the chosen live listener",
			"exit_codes":    map[string]int{"completed_or_accepted": 0, "operation_failed": 1, "invalid_input": 2, "user_action_required": 3, "wait_timeout": 4},
			"guide":         "https://claude-cage.com/docs/agent/",
			"scope":         scopeHelp,
			"request":       map[string]any{"methods": []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}, "path": "relative /api/ endpoint from the UI", "binary": "--input FILE --content-type application/octet-stream; --output ABSOLUTE_NEW_FILE", "native": nativeHelp},
			"job_retention": "the latest job and the job it replaced (initiator records agent/desktop/setup; canceled_by and superseded_by name the cancellation source and replacement job when a running job is canceled or replaced by a stop); query promptly and never resubmit an unknown mutation automatically",
		}
		return finish(data, nil)
	case "init":
		if clientOnly {
			return finish(initClient(filepath.Dir(path)))
		}
		return finish(workload.Init(path))
	case "service.start":
		if clientOnly {
			return finish(nil, &desktopclient.AgentError{Code: "user_action_required", Message: "Open the installed Cage client to start its connection service", NextAction: "open_desktop"})
		}
		startup, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := workload.Start(startup, path); err != nil {
			return finish(nil, err)
		}
		return finish(map[string]bool{"service_ready": true}, nil)
	case "host.inspect":
		if clientOnly {
			return finish(targetVirtualizationNote("client"), nil)
		}
		probe, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return finish(workload.Inspect(probe), nil)
	case "doctor":
		if *scope != "local" {
			endpoint := "/api/client/context"
			if *scope == "selected" {
				endpoint = "/api/status"
			}
			response, err := desktopclient.AgentRequest(ctx, path, target, "GET", endpoint, nil, "", "")
			return finish(map[string]any{"scope": *scope, "snapshot": response.Data, "note": "Read-only snapshot of the explicit target. No repairs were applied.", "host_virtualization": targetVirtualizationNote(*scope)}, err)
		}
		return finish(workload.Doctor(ctx, path), nil)
	case "diagnostics":
		if *scope != "local" {
			result, err := desktopclient.AgentRequest(ctx, path, target, "GET", "/api/diagnostics/export", nil, "", *output)
			return finish(result, err)
		}
		if err := desktopclient.ExportAgentDiagnostics(path, *output); err != nil {
			return finish(nil, err)
		}
		return finish(map[string]string{"path": *output}, nil)
	case "socket":
		if *input != "" || *output != "" || *wait != 0 {
			return bad("socket uses NDJSON stdin/stdout and no input/output/wait flags")
		}
		inputStream, ok := stdin.(io.ReadCloser)
		if !ok {
			inputStream = io.NopCloser(stdin)
		}
		err := desktopclient.AgentSocket(ctx, path, target, operand, inputStream, stdout)
		return finish(nil, err)
	case "request":
		if reader == nil && operand != "GET" && operand != "HEAD" {
			reader = strings.NewReader("{}")
		}
		result, err := desktopclient.AgentRequest(ctx, path, target, operand, requestPath, reader, *contentType, *output)
		var shape struct {
			ID      string `json:"id"`
			Running bool   `json:"running"`
		}
		_ = json.Unmarshal(result.Data, &shape)
		if result.HTTPStatus == 202 || (shape.ID != "" && shape.Running) {
			reply.Status = "accepted"
		}
		return finish(result, err)
	case "call", "job":
		var result desktopclient.AgentResponse
		if command == "call" && directCommand(target, operand) {
			return finish(nil, &desktopclient.AgentError{Code: "unknown_operation", Message: operand + " is a top-level command, not a call operation. Run cage agent " + operand + " without call.", NextAction: operand})
		}
		if command == "call" {
			body := []byte("{}")
			// Input is read only with --input. Data already waiting on stdin
			// means the caller expected it to be read; do not run the
			// operation as if no fields had been given.
			if f, ok := stdin.(*os.File); ok && *input == "" && pendingInput(f) {
				return bad("Standard input has data, but call reads input only with --input - or --input FILE. Repeat the call with --input -.")
			}
			if *input != "" {
				body, err = io.ReadAll(io.LimitReader(reader, (12<<20)+4))
				if err != nil {
					return bad(localFileError("--input", err))
				}
				// Windows PowerShell 5.1 writes a UTF-8 BOM by default (Set-Content -Encoding UTF8).
				body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
			}
			var object map[string]json.RawMessage
			if len(body) > 12<<20 || json.Unmarshal(body, &object) != nil || object == nil {
				return bad("Input must be one JSON object of at most 12 MiB.")
			}
			for _, op := range target.Operations() {
				if op.Name == operand && !op.Mutates && len(object) > 0 {
					return bad("Read operations accept no input fields.")
				}
			}
			result, err = desktopclient.AgentCallTarget(ctx, path, target, operand, body)
		} else {
			result, err = desktopclient.AgentRequest(ctx, path, target, "GET", "/api/agent/jobs/"+operand, nil, "", "")
		}
		if err != nil {
			return finish(nil, err)
		}

		data := result.Data
		var job controlapi.Job
		_ = json.Unmarshal(data, &job)
		var shape map[string]json.RawMessage
		_ = json.Unmarshal(data, &shape)
		if _, isJob := shape["running"]; job.ID == "" || !isJob {
			var native struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			}
			_ = json.Unmarshal(data, &native)
			if (clientOnly && result.HTTPStatus == http.StatusAccepted) || native.Status == "pending" || native.Status == "running" {
				reply.Status = "accepted"
			}
			if native.Status == "failed" {
				return finish(data, &desktopclient.AgentError{Code: "native_failed", Message: native.Error, NextAction: "status"})
			}
			return finish(data, nil)
		}
		if *wait > 0 && job.Running {
			data, err = agentWaitTarget(ctx, path, target, job.ID, *wait)
			if err != nil {
				return finish(data, err)
			}
			_ = json.Unmarshal(data, &job)
		}
		if job.Running {
			reply.Status = "accepted"
			return finish(data, nil)
		}
		if job.Canceled {
			message := "The original job was canceled. Inspect status before retrying."
			if job.CanceledBy != "" {
				message = "The original job was canceled by " + job.CanceledBy + ". Inspect status before retrying."
			}
			return finish(data, &desktopclient.AgentError{Code: "job_canceled", Message: message, NextAction: "status"})
		}
		if job.Error != "" {
			return finish(data, jobFailure(job))
		}
		return finish(data, nil)
	default:
		return bad("Unknown agent command. Run cage agent capabilities.")
	}
}

// initClient prepares storage. The config path also identifies a controller
// profile, but a client never loads or writes a local VM configuration.
func initClient(dir string) (any, error) {
	if info, err := os.Lstat(dir); err == nil {
		if !info.IsDir() {
			return nil, errors.New("client profile must be a directory")
		}
		return map[string]bool{"created": false}, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := host.EnsurePrivateDir(dir); err != nil {
		return nil, err
	}
	return map[string]bool{"created": true}, nil
}

func agentWaitTarget(parent context.Context, path string, target desktopclient.AgentTarget, id string, duration time.Duration) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(parent, duration)
	defer cancel()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var latest json.RawMessage
	for {
		select {
		case <-ctx.Done():
			return latest, &desktopclient.AgentError{Code: "wait_timeout", Message: "Waiting ended; the job may still be running. Query the same job id.", NextAction: "job " + id, Retryable: true}
		case <-tick.C:
			response, err := desktopclient.AgentRequest(ctx, path, target, "GET", "/api/agent/jobs/"+id, nil, "", "")
			data := response.Data
			if ctx.Err() != nil {
				continue
			}
			if err != nil {
				return latest, err
			}
			latest = data
			var job controlapi.Job
			if json.Unmarshal(data, &job) != nil || job.ID != id {
				return data, &desktopclient.AgentError{Code: "job_not_found", Message: "Original job state is unavailable. Inspect status before retrying.", NextAction: "status"}
			}
			if !job.Running {
				return data, nil
			}
		}
	}
}

// jobFailure maps a finished, failed job. Only a failure the controller
// recorded as clearing by itself is retryable; everything else, including an
// interrupted or broken package state and missing permissions, is not.
func jobFailure(job controlapi.Job) *desktopclient.AgentError {
	if job.Recovery == controlapi.PackageManagerBusyRecovery {
		return &desktopclient.AgentError{
			Code:       "package_manager_busy",
			Message:    job.Error,
			NextAction: JobRetryAction(job.Kind),
			Retryable:  true,
		}
	}
	return &desktopclient.AgentError{Code: "job_failed", Message: job.Error, NextAction: "doctor"}
}

// JobRetryAction names the operation that submits the same work again.
func JobRetryAction(kind string) string {
	switch kind {
	case "start", "setup":
		return "environment.start"
	case "environment-update":
		return "environment.update"
	case "environment-tools":
		return "environment.tools"
	}
	return "status"
}

// directCommand reports top-level commands that agents sometimes pass to call
// because next_action names them.
func directCommand(target desktopclient.AgentTarget, name string) bool {
	for _, op := range target.Operations() {
		if op.Name == name {
			return false
		}
	}
	switch name {
	case "capabilities", "doctor", "init", "service.start", "host.inspect", "routes", "diagnostics":
		return true
	}
	return false
}

const clientVirtualizationNote = "轻量客户端连接远程主机，本机不运行虚拟机，无需本机虚拟化。远程主机的虚拟化由该主机检查：在远程主机上运行 cage agent doctor 或 cage agent host.inspect。"

// targetVirtualizationNote: a doctor aimed at another listener reads that
// target's snapshot; this machine's probe would not describe its host.
func targetVirtualizationNote(scope string) map[string]any {
	if scope == "client" {
		return map[string]any{"code": "host_virtualization_not_applicable", "status": "not_applicable", "next_action": "",
			"message": clientVirtualizationNote}
	}
	return map[string]any{"code": "host_virtualization_not_checked", "status": "unknown", "next_action": "host.inspect",
		"message": "doctor --scope " + scope + " 只读取所选目标的快照，本机虚拟化探测不能代表该目标所在主机。目标在本机时运行 cage agent host.inspect；远程主机请在该主机上运行 cage agent doctor。"}
}

func localFileError(option string, err error) string {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return option + " not found."
	case errors.Is(err, os.ErrPermission):
		return option + " permission denied."
	default:
		return option + " is invalid or inaccessible."
	}
}
