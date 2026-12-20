package managedproxy

import (
	"net"
	"strings"
)

// Quantumult X sample.conf uses comma-separated key=value fields. Read only
// local declarations. Remote lists, scripts and rewrite rules are not nodes.
func quantumultNodes(data []byte) (nodes []map[string]any, reasons []string, ok bool) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	sectioned, local := false, false
	for raw := range strings.Lines(text) {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !sectioned && len(nodes) != 0 {
				return nil, nil, false
			}
			sectioned, local = true, strings.EqualFold(line, "[server_local]")
			continue
		}
		if sectioned && !local {
			continue
		}
		key, _, _ := strings.Cut(line, "=")
		if !local && !strings.EqualFold(strings.TrimSpace(key), "vless") {
			return nil, nil, false
		}
		node, reason := quantumultNode(line)
		nodes = append(nodes, node)
		reasons = append(reasons, reason)
		if len(nodes) > 3000 {
			break // parseSourceNodes reports the common limit.
		}
	}
	return nodes, reasons, len(nodes) > 0
}

func quantumultNode(line string) (map[string]any, string) {
	const unsupported = "Quantumult X 节点参数无效或暂不支持，请改用 Clash/Mihomo YAML"
	fields := map[string]string{}
	for part := range strings.SplitSeq(line, ",") {
		key, value, ok := strings.Cut(part, "=")
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		if !ok || value == "" || fields[key] != "" {
			return nil, unsupported
		}
		switch key {
		case "vless", "method", "password", "obfs", "obfs-host", "obfs-uri", "tag":
		case "tls-verification", "fast-open", "udp-relay":
			if value != "true" && value != "false" {
				return nil, unsupported
			}
		default:
			return nil, unsupported
		}
		fields[key] = value
	}
	host, port, err := net.SplitHostPort(fields["vless"])
	tls := fields["obfs"] == "wss"
	if err != nil || fields["method"] != "none" || fields["password"] == "" ||
		(!tls && (fields["obfs"] != "ws" || fields["tls-verification"] != "")) {
		return nil, unsupported
	}
	wsHost := fields["obfs-host"]
	if wsHost != "" {
		if _, err := normalizeNodeHost(wsHost); err != nil {
			return nil, unsupported
		}
	}
	node := map[string]any{"type": "vless", "name": fields["tag"], "server": host, "port": port,
		"uuid": fields["password"], "tfo": fields["fast-open"] == "true"}
	if tls {
		node["tls"] = true
		node["skip-cert-verify"] = fields["tls-verification"] == "false"
		setString(node, "servername", wsHost)
	}
	if err := applyTransport(node, "ws", fields["obfs-uri"], wsHost, "", ""); err != nil {
		return nil, unsupported
	}
	return node, ""
}
