package desktopclient

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/Lee-xeo/Claude-Cage/internal/controlapi"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

const AgentProtocol = 1

type AgentOperation struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Mutates      bool           `json:"mutates"`
	InputSchema  map[string]any `json:"input_schema"`
	method, path string
}

// Named operations are discoverable shortcuts for the same production handlers.
// AgentRequest also accepts UI endpoints so the shortcut list is not a permission boundary.
func AgentOperations() []AgentOperation { return (AgentTarget{}).Operations() }

// Operations describes the connection protocol implemented by this listener.
// Both listeners send the same workload operations to the chosen controller.
func (target AgentTarget) Operations() []AgentOperation {
	object := func(fields map[string]string) map[string]any {
		properties := map[string]any{}
		for name, kind := range fields {
			if kind == "array" {
				properties[name] = map[string]any{"type": kind, "items": map[string]string{"type": "string"}}
			} else {
				properties[name] = map[string]string{"type": kind}
			}
		}
		return map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	}
	from := func(value any) map[string]any { return agentSchema(reflect.TypeOf(value)) }

	var ops []AgentOperation
	add := func(name, description, method, path string, schema map[string]any) {
		ops = append(ops, AgentOperation{Name: name, Description: description, Mutates: method != "GET", InputSchema: schema, method: method, path: path})
	}
	get := func(name, description, path string) { add(name, description, "GET", path, object(nil)) }
	post := func(name, description, path string, schema map[string]any) {
		add(name, description, "POST", path, schema)
	}
	get("status", "Environment readiness, network checks and current job; while the account is locked returns only readiness and job progress with account_locked=true", "/api/status")
	get("account.status", "Account presence and lock state; no credentials", "/api/account")
	post("account.create", "Create an account only on an empty profile; user chooses the password. Returns a recovery_key once; deliver it privately to the user for secure storage", "/api/account/create", object(map[string]string{"username": "string", "password": "string", "confirm_password": "string", "avatar": "string"}))
	post("account.unlock", "Unlock using a user-provided password via private input", "/api/account/unlock", object(map[string]string{"password": "string"}))
	get("settings.get", "Read settings without proxy credentials", "/api/settings")
	post("settings.patch", "Merge specified fields under the operation lock; dry_run validates without writing; save_static_draft saves a pending non-mainland static IP baseline while keeping egress closed if live exit probing fails", "/api/agent/settings", object(map[string]string{"patch": "object", "dry_run": "boolean", "save_static_draft": "boolean"}))
	// Include the production Settings schema inside the patch field.
	ops[len(ops)-1].InputSchema["properties"].(map[string]any)["patch"] = from(controlapi.Settings{})
	ops[len(ops)-1].InputSchema["properties"].(map[string]any)["patch"].(map[string]any)["properties"].(map[string]any)["exit_policy"] = object(map[string]string{"mode": "string", "scope": "string", "ip": "string", "country_code": "string", "region": "string", "city": "string"})
	post("settings.restore", "Restore the saved previous settings and restart the environment; inspect status and obtain permission to interrupt work first", "/api/restore", object(nil))
	get("proxy.status", "List source and node IDs without subscription URLs or node secrets", "/api/proxy")
	proxyFields := from(controlapi.ProxyInput{})["properties"].(map[string]any)
	proxy := func(action, description string, required []string, optional ...string) map[string]any {
		schema := object(nil)
		properties := schema["properties"].(map[string]any)
		for _, name := range slices.Concat(required, optional) {
			properties[name] = proxyFields[name]
		}
		if len(required) > 0 {
			schema["required"] = required
		}
		post("proxy."+action, description, "/api/proxy/"+action, schema)
		return schema
	}
	importSchema := proxy("import", "Create a source from a name and either Clash/Mihomo YAML, share links (content), or an HTTPS subscription (url). Check proxy_import counts and look up skipped nodes in proxy.status by source_id before retrying.", []string{"name"}, "content", "url", "host_download", "interval_hours")
	importSchema["anyOf"] = []map[string][]string{{"required": {"content"}}, {"required": {"url"}}}
	proxy("refresh", "Refresh the source id from proxy.status. Local sources need new content. Use confirm_refresh with the reviewed job ID to confirm a conflicting update.", []string{"id"}, "content", "host_download", "confirm_refresh")
	proxy("edit", "Edit a source by id from proxy.status. Supply its name, an optional subscription URL and the refresh interval in hours. Omitting the interval selects manual refresh.", []string{"id", "name"}, "url", "interval_hours")
	editNode := proxy("edit-node", "Set server and server_port on a local node, or reality_mlkem on a VLESS REALITY node. Use source to follow the subscription or local profile, on or off to retain a local choice across refreshes. Read id and node_id from proxy.status.", []string{"id", "node_id"}, "server", "server_port", "reality_mlkem")
	editNode["anyOf"] = []map[string][]string{{"required": {"server", "server_port"}}, {"required": {"reality_mlkem"}}}
	editNode["properties"].(map[string]any)["reality_mlkem"] = map[string]any{"type": "string", "enum": []string{"source", "on", "off"}}
	proxy("delete", "Remove the source identified by id from proxy.status.", []string{"id"})
	proxy("select", "Select one exit by node_id. For multiple hops use proxy.route.", []string{"node_id"}, "port")
	routeSchema := proxy("route", "Apply node_ids or structured hops in order from entry to final exit. The final hop must be a single node. If proxy_check_pending is true, the route was applied without verifying connectivity. Use settings.probe to check the exit.", nil, "node_ids", "hops", "port")
	routeSchema["oneOf"] = []map[string][]string{{"required": {"node_ids"}}, {"required": {"hops"}}}
	routeSchema["examples"] = []map[string][]string{{"node_ids": {"relay-node-id", "exit-node-id"}}}
	proxy("restart", "Restart the current proxy route, optionally changing its listening port.", nil, "port")
	proxy("stop", "Stop the proxy and close external networking.", nil)
	get("guest.options", "Whether the environment is new, and any installation an earlier version left unfinished", "/api/environment/guest-systems")
	get("initialization.status", "Read initial setup state; desktop_active indicates desktop first-run onboarding is active", "/api/environment/initialization")
	post(AgentInitializationRecovery, "action: begin, install, release or complete; release lets the agent start the environment while desktop first-run onboarding is open; complete requires verified readiness", "/api/environment/initialization", object(map[string]string{"action": "string"}))
	post("environment.start", "Start or resume installation. Omit guest_system for an existing environment; returns state_conflict while desktop first-run onboarding is active unless initialization.set release was called", "/api/start", from(controlapi.GuestInstallRequest{}))
	post("environment.stop", "Stop the environment and active terminals; preserves persistent data", "/api/stop", object(nil))
	get("environment.versions", "Read installed component and tool versions", "/api/environment/versions")
	post("environment.update", "Update guest components; may restart guest services", "/api/environment/update", object(nil))
	post("environment.tools", "Update tools to this build's versions", "/api/environment/tools", object(nil))
	get("resources.get", "Read platform resource limits and recommendations", "/api/environment/resources")
	post("resources.set", "Save allocation={automatic,memory_gib,cpus}; send {} separately to apply and restart", "/api/environment/resources", object(map[string]string{"allocation": "object"}))
	ops[len(ops)-1].InputSchema["properties"].(map[string]any)["allocation"] = object(map[string]string{"automatic": "boolean", "memory_gib": "integer", "cpus": "integer"})
	get("storage.get", "Read storage location and migration prerequisites", "/api/environment/storage")
	post("storage.set", "Choose a new storage directory. Copy directory, has_environment and missing from storage.get into previous, migrate and missing. Migration stops running tasks.", "/api/environment/storage", from(controlapi.StorageChangeRequest{}))
	post("network.check", "Run existing safety checks; may reopen networking when checks pass", "/api/safety/check", object(nil))
	post("network.pause", "Close external networking and persist pause intent", "/api/safety/close", object(nil))
	post("project.open", "Grant access only to a user-authorized directory; add=true remembers the grant", "/api/projects/open", object(map[string]string{"workspace": "string", "add": "boolean", "activate": "boolean"}))
	post("project.save", "Save a named project with user-authorized folders. For a new project, omit workspace; the first folder becomes its stable default directory. To edit, provide its existing workspace and keep that folder. Returns approval if macOS authorization is needed; retry the same request after approval", "/api/projects/save", from(controlapi.ProjectGroup{}))
	post("project.remove", "Remove a project and revoke every bound folder share. Close its terminals, running sessions and editors first. Preserve files and history", "/api/projects/remove", object(map[string]string{"workspace": "string"}))
	post("project.refresh", "Linux guests only: forget cached names and attributes of project files so host-side changes show at once", "/api/projects/refresh", object(nil))

	for _, action := range []string{"profile", "password", "lock", "logout", "suspend"} {
		schema := object(nil)
		if action == "profile" {
			schema = object(map[string]string{"username": "string", "avatar": "string"})
		}
		if action == "password" {
			schema = object(map[string]string{"old_password": "string", "password": "string", "confirm_password": "string"})
		}
		post("account."+action, "Same account action and verification as the workbench", "/api/account/"+action, schema)
	}
	get("appearance.get", "Read complete appearance and saved themes", "/api/appearance")
	post("appearance.set", "Save complete appearance using the workbench validator", "/api/appearance", from(controlapi.Appearance{}))
	get("appearance.codex", "Read the same local Codex appearance import as the UI", "/api/appearance/codex")
	post("appearance.guest-theme", "Record and sync the resolved light or dark appearance variant to the guest environment when guest theme sync is enabled", "/api/appearance/guest-theme", object(map[string]string{"variant": "string"}))
	post("settings.probe", "Probe actual exit location for a complete settings draft", "/api/settings/probe", from(controlapi.Settings{}))
	post("settings.dns_check", "Test configured encrypted DNS endpoints through the selected proxy for a complete settings draft", "/api/settings/dns-check", from(controlapi.Settings{}))
	get("proxy.connections", "Inspect live proxy connections", "/api/proxy/connections")
	get("proxy.logs", "Inspect proxy logs", "/api/proxy/logs")
	post("proxy.delay", "Measure one node (node_id) or up to 300 nodes four at a time (node_ids); returns per-node results and the fastest working node as best without changing the selection", "/api/proxy/delay", object(map[string]string{"node_id": "string", "node_ids": "array"}))
	add("guest.reselect", "Clear only the same unstarted installation the UI can reselect", "DELETE", "/api/environment/guest-systems", object(map[string]string{"id": "string"}))
	get("claude-accounts.get", "Read account roster, quotas, scheduling and per-account setup notices", "/api/claude-accounts")
	post("claude-accounts.change", "Apply the same join, cancel, update, scheduling, refresh and removal actions as the UI", "/api/claude-accounts", from(controlapi.ClaudeAccountInput{}))
	get("vault.get", "List metadata; passwords remain hidden exactly as in the UI", "/api/vault")
	post("vault.change", "Save/delete/unblock; reveal requires the same account_password reauthentication as the UI", "/api/vault", object(map[string]string{"action": "string", "entry": "object", "id": "string", "origin": "string", "account_password": "string"}))
	ops[len(ops)-1].InputSchema["properties"].(map[string]any)["entry"] = from(controlapi.VaultEntry{})
	post("vault.browser", "Use the browser vault's existing save/fill/block actions", "/api/vault/browser", from(controlapi.VaultBrowserInput{}))
	get("mobile.get", "Inspect paired mobile devices", "/api/mobile-pair")
	post("mobile.pair", "Generate a phone pairing invitation", "/api/mobile-pair", object(map[string]string{"admin": "string", "relay": "string"}))
	add("mobile.remove", "Remove one paired device by id, or all paired devices when id is omitted", "DELETE", "/api/mobile-pair", object(map[string]string{"id": "string"}))
	get("tailscale.get", "Read guest private-network state", "/api/tailscale")
	for _, action := range []string{"install", "connect", "login", "disconnect", "logout", "control-server", "add-key", "remove-key"} {
		schema := object(nil)
		if action == "add-key" || action == "remove-key" {
			schema = object(map[string]string{"key": "string"})
		} else if action == "control-server" {
			schema = object(map[string]string{"control_url": "string"})
		}
		post("tailscale."+action, "Run the same Tailscale action as the workbench", "/api/tailscale/"+action, schema)
	}
	get("browser.preferences.get", "Read the browser homepage", "/api/browser/preferences")
	post("browser.preferences.set", "Apply and persist the browser homepage with the same rollback as the UI", "/api/browser/preferences", object(map[string]string{"browser_home_url": "string"}))
	get("browser.tabs", "Read browser tabs and state", "/api/browser/tabs")
	for _, action := range []string{"settings", "cookies", "history", "extensions", "internal-page", "info", "new", "activate", "close", "navigate", "back", "forward", "reload", "editor", "editor-restart", "split"} {
		post("browser."+action, "Use the browser's existing workbench action", "/api/browser/"+action, from(controlapi.BrowserInput{}))
	}
	get("favorites.get", "Read bookmarks and folders", "/api/favorites")
	post("favorites.change", "Save, move, reorder or delete using the same collection owner", "/api/favorites", from(controlapi.FavoriteChange{}))
	get("terminals.get", "Read terminal sessions", "/api/terminals")
	post("terminals.create", "Create the same shell/Claude terminal as the UI", "/api/terminals", from(controlapi.TerminalRequest{}))
	scope := "desktop"
	if target.Scope == "client" {
		scope = "client"
	}
	get("client.context", "Read the desktop connection generation; use "+scope+" scope", "/api/client/context")
	get("client.hosts", "Read saved SSH hosts; use "+scope+" scope", "/api/client/hosts")
	post("client.hosts.create", "Save an SSH host through the desktop store", "/api/client/hosts", from(remotehost.HostProfile{}))
	if target.Scope == "client" {
		post("client.connect", "Connect to a saved SSH host by host_id; only set deploy with explicit permission", "/api/client/connect", from(clientConnectRequest{}))
		post("client.disconnect", "Disconnect the selected connection_id without stopping the remote workload", "/api/client/disconnect", from(clientDisconnectRequest{}))
	} else {
		get("client.local-status", "Inspect local workload from the desktop chooser", "/api/client/local-status")
		for _, action := range []string{"candidate", "commit", "cancel", "disconnect", "local-stop"} {
			post("client."+action, "Use the desktop chooser's same explicit connection/candidate protocol", "/api/client/"+action, from(SwitchRequest{}))
		}
		post("client.trusted-login", "Use resume/enable/disable/protect through the desktop's native trusted-login owner; a fresh profile registers with account.create first", "/api/client/trusted-login", object(map[string]string{"action": "string", "password": "string", "connection_id": "string"}))
	}
	post("native.submit", "Queue an existing native bridge action or clientPreferences request for the desktop window; use "+scope+" scope", "/api/agent/native", object(map[string]string{"request": "object", "connection_id": "string"}))

	get("diagnostics.status", "Read log collection status", "/api/diagnostics")
	return ops
}

func AgentCall(ctx context.Context, configPath, operation string, input json.RawMessage) (json.RawMessage, error) {
	result, err := AgentCallTarget(ctx, configPath, AgentTarget{}, operation, input)
	return result.Data, err
}

func agentValidateInput(input json.RawMessage, op AgentOperation) error {
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	var value map[string]json.RawMessage
	if json.Unmarshal(input, &value) != nil || value == nil {
		return &AgentError{Code: "invalid_input", Message: "Expected one JSON object.", NextAction: "capabilities"}
	}
	properties := op.InputSchema["properties"].(map[string]any)
	for key := range value {
		if _, ok := properties[key]; !ok {
			return &AgentError{Code: "invalid_input", Message: "Unknown input field for " + op.Name + ". " + op.Description, NextAction: "capabilities"}
		}
	}
	return nil
}

func AgentJob(ctx context.Context, configPath, id string) (json.RawMessage, error) {
	if len(id) != 12 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, &AgentError{Code: "invalid_input", Message: "Expected a 12-character job id.", NextAction: "status"}
	}
	return agentRequest(ctx, configPath, "GET", "/api/agent/jobs/"+id, nil)
}

func agentRequest(ctx context.Context, configPath, method, path string, input json.RawMessage) (json.RawMessage, error) {
	response, err := AgentRequest(ctx, configPath, AgentTarget{}, method, path, strings.NewReader(string(input)), "application/json", "")
	return response.Data, err
}

var agentOperationNames = sync.OnceValue(func() map[string]bool {
	names := map[string]bool{}
	for _, op := range append(AgentOperations(), (AgentTarget{Scope: "client"}).Operations()...) {
		names[op.Name] = true
	}
	return names
})

func agentRedact(data string) string {
	var value any
	if json.Unmarshal([]byte(data), &value) != nil {
		return diagnostics.Redact(data)
	}
	var clean func(any)
	clean = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			for key, item := range v {
				if text, ok := item.(string); ok && (key == "error" || key == "log" || key == "message" || key == "reason" || strings.HasSuffix(key, "_error")) {
					v[key] = diagnostics.Redact(text)
				} else {
					clean(item)
				}
			}
		case []any:
			for _, item := range v {
				clean(item)
			}
		}
	}
	clean(value)
	body, _ := json.Marshal(value)
	return string(body)
}

func agentSchema(t reflect.Type) map[string]any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		properties := map[string]any{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			if f.Anonymous {
				for name, schema := range agentSchema(f.Type)["properties"].(map[string]any) {
					properties[name] = schema
				}
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name != "" && name != "-" {
				properties[name] = agentSchema(f.Type)
			}
		}
		return map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": agentSchema(t.Elem())}
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": agentSchema(t.Elem())}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	default:
		return map[string]any{"type": "string"}
	}
}
