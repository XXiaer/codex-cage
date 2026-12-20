package managedproxy

import (
	"errors"
	"strings"

	"go.yaml.in/yaml/v3"
)

// NodeHosts is scoped to one import. Never install subscription hosts into
// Mihomo's global resolver: the same name can refer to different servers in
// two subscriptions, or be requested by a web page.
type NodeHosts map[string]string

func (h *NodeHosts) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	var raw map[string]any
	if err := node.Decode(&raw); err != nil {
		return err
	}
	hosts := make(NodeHosts)
	local := newLocalServers()
	for pattern, value := range raw {
		prefix := ""
		for _, p := range []string{"+.", "*.", "."} {
			if strings.HasPrefix(pattern, p) {
				prefix, pattern = p, pattern[len(p):]
				break
			}
		}
		host, err := normalizeNodeHost(pattern)
		key := normalizeLookupHostname(host)
		if err != nil || key == "" {
			continue
		}
		key = prefix + key
		target := nodeHostTarget(value, &local)
		if prev, exists := hosts[key]; exists && prev != target {
			target = "" // Ambiguous after case folding.
		}
		hosts[key] = target
	}
	*h = hosts
	return nil
}

// A node has one dial address. For an IP list prefer the first usable IPv4,
// as the core otherwise enables IPv6 lookups for every node on the route.
func nodeHostTarget(value any, local *localServers) string {
	list, ok := value.([]any)
	if !ok {
		list = []any{value}
	}
	var ipv6 string
	for _, item := range list {
		raw, _ := item.(string)
		host, err := normalizeNodeHost(raw)
		if err != nil || local.contains(host) || strings.EqualFold(host, "lan") {
			continue
		}
		ip, literal := parseLiteralServerIP(host)
		if !literal {
			if len(list) == 1 && normalizeLookupHostname(host) != "" {
				return host
			}
			continue
		}
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || isTailscaleAddr(ip) || fakeIPPrefix.Contains(ip) {
			continue
		}
		if ip.Is4() {
			return ip.String()
		}
		if ipv6 == "" {
			ipv6 = ip.String()
		}
	}
	return ipv6
}

// Exact matches precede one-label wildcards and subdomain suffixes.
func (h NodeHosts) match(name string) string {
	if _, ok := h[name]; ok {
		return name
	}
	if _, ok := h["+."+name]; ok {
		return "+." + name
	}
	for suffix, first := name, true; ; first = false {
		_, rest, ok := strings.Cut(suffix, ".")
		if !ok {
			return ""
		}
		suffix = rest
		if _, ok := h["*."+suffix]; first && ok {
			return "*." + suffix
		}
		if _, ok := h["."+suffix]; ok {
			return "." + suffix
		}
		if _, ok := h["+."+suffix]; ok {
			return "+." + suffix
		}
	}
}

func (h NodeHosts) resolve(server string, used NodeHosts) (string, error) {
	current := server
	seen := map[string]bool{}
	for {
		name := normalizeLookupHostname(current)
		key := h.match(name)
		if key == "" {
			return current, nil
		}
		if used != nil {
			used[key] = h[key]
		}
		// The same chain can be referenced by thousands of imported nodes.
		if len(seen) >= 32 {
			return "", errors.New("节点的 hosts 域名映射超过 32 层")
		}
		if seen[key] {
			return "", errors.New("节点的 hosts 域名映射存在循环")
		}
		seen[key] = true
		current = h[key]
		if current == "" {
			return server, nil // Ignore the whole unsafe mapping, not just its last link.
		}
	}
}

// Collect keeps only the mappings needed by this node in a local snapshot.
// Resolve again at import so invalid chains get the same per-node diagnostics.
func (h NodeHosts) Collect(node map[string]any, used NodeHosts) {
	for _, raw := range nodeServers(node) {
		if host, err := normalizeNodeHost(raw); err == nil {
			_, _ = h.resolve(host, used)
		}
	}
}

func (h NodeHosts) apply(p map[string]any) error {
	if len(h) == 0 {
		return nil
	}
	for _, endpoint := range dialEndpoints(p) {
		server, _ := endpoint["server"].(string)
		target, err := h.resolve(server, nil)
		if err != nil {
			return err
		}
		if target == server {
			continue
		}
		if err := preserveServerName(p, server); err != nil {
			return err
		}
		endpoint["server"] = target
	}
	return nil
}

// Changing the dial address must not change the default certificate name
// or override an explicit name or WebSocket Host supplied by the provider.
func preserveServerName(p map[string]any, server string) error {
	key := "sni"
	tls := endpointOption(p, "tls")
	switch p["type"] {
	case "vmess", "vless":
		if tls == nil || tls == false {
			return nil
		}
		key = "servername"
		if endpointOption(p, "network") == "ws" {
			headers := p
			for _, field := range []string{"ws-opts", "headers"} {
				if err := normalizeImportKeys(headers, field); err != nil {
					return err
				}
				if headers[field] == nil {
					headers[field] = map[string]any{}
				}
				var ok bool
				headers, ok = headers[field].(map[string]any)
				if !ok {
					return errors.New("WebSocket 参数无效，无法保留原节点域名")
				}
			}
			if endpointOption(headers, "host") == nil {
				headers["Host"] = server
			}
			return nil
		}
	case "http":
		if tls == nil || tls == false {
			return nil
		}
	case "socks5":
		if tls != nil && tls != false {
			return errors.New("SOCKS5 TLS 节点无法在更换地址时保留证书域名")
		}
		return nil
	case "trojan", "anytls", "tuic", "hysteria", "hysteria2":
	default:
		return nil
	}
	if err := normalizeImportKeys(p, key); err != nil {
		return err
	}
	if p[key] == nil || p[key] == "" {
		p[key] = server
	}
	return nil
}
