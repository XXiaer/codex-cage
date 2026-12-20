package managedproxy

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestQuantumultWebSocketImport(t *testing.T) {
	const wss = "vless=edge.example:443, method=none, password=00000000-0000-4000-8000-000000000001, obfs=wss, obfs-host=cdn.example, obfs-uri=/ws?a=b, tls-verification=true, fast-open=false, udp-relay=false, tag=Secure"
	const ws = "vless=edge.example:80,method=none,password=00000000-0000-4000-8000-000000000002,obfs=ws,obfs-uri=/chat,tag=Plain"
	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	data := "\ufeff[general]\r\n[server_local]\r\n; ignored\r\n" + wss + "\n" + ws + "\n" + ws + ",private=secret\n[rewrite_local]\n" + ws + "\n[server_remote]\nhttps://unused.example/secret"
	if err := s.Import("sample", "", []byte(data), "test", 0, ""); err != nil {
		t.Fatal(err)
	}
	src := s.Sources[0]
	if len(src.Nodes) != 2 || len(src.Skipped) != 1 || !strings.Contains(src.Skipped[0].Reason, "Quantumult X") || strings.Contains(src.Skipped[0].Reason, "secret") {
		t.Fatalf("unexpected import report: %d nodes, %+v", len(src.Nodes), src.Skipped)
	}
	n := src.Nodes[0]
	opts := map[string]any{"headers": map[string]any{"Host": "cdn.example"}, "path": "/ws?a=b"}
	if n.Name != "Secure" || n.Config["tls"] != true || n.Config["skip-cert-verify"] == true || n.Config["servername"] != "cdn.example" || !reflect.DeepEqual(n.Config["ws-opts"], opts) || src.Nodes[1].Config["tls"] == true {
		t.Fatal("changed WebSocket, SNI, verification, or transport")
	}
	if os.Getenv("CAGE_PROXY_INTEGRATION") == "1" {
		s.Selected = n.ID
		if err := Validate(t.Context(), profile, s); err != nil {
			t.Fatal(err)
		}
	}
	plain, err := Parse([]byte(strings.Replace(wss, "verification=true", "verification=false", 1)), "test")
	if err != nil || len(plain) != 1 || plain[0].Config["skip-cert-verify"] != true {
		t.Fatal("pasted WSS options changed", err)
	}
	for _, line := range []string{wss + ", password=private-value", ws + ",tls-verification=true", wss + ",tls13=true", wss + ",dialer-proxy=private-value", strings.Replace(wss, "edge.example", "127.0.0.1", 1), "[server_remote]\n" + wss} {
		if _, err := Parse([]byte(line), "test"); err == nil || strings.Contains(err.Error(), "private-value") {
			t.Fatal("unsafe or ambiguous input", err)
		}
	}
}
