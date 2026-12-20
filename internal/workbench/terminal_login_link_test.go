package workbench

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTerminalLoginLinkUsesPersistentBrowser(t *testing.T) {
	const address = "https://claude.com/cai/oauth/authorize?state=fixture&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback"
	s := testServer(t)
	s.ready = true
	terminal := newTerminalSession(nil)
	terminal.id = "1234567890abcdef"
	s.terminals.sessions = map[string]*terminalSession{terminal.id: terminal}
	links := captureBrowserLinks(t, s)
	w := request(s, "POST", "/api/terminals/"+terminal.id+"/login-link", s.origin, `{"url":"`+address+`"}`, true)
	if w.Code != 200 || len(links) != 1 || strings.Contains(w.Body.String(), "fixture") {
		t.Fatal(w.Code, w.Body.String())
	}
	got := <-links
	var result map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result["desktop_instance_id"] != got.display || !validClaudeID(got.display) || got.url != address || got.account != "" {
		t.Fatal("wrong browser or lost authorization parameters")
	}
	close(terminal.done)
}

func TestClaudeAuthorizationURL(t *testing.T) {
	for _, valid := range []string{
		"https://claude.ai/oauth/authorize?x=1",
		"https://claude.com/cai/oauth/authorize/?x=1",
	} {
		if !claudeAuthorizationURL(valid) {
			t.Fatalf("rejected %q", valid)
		}
	}
	for _, invalid := range []string{
		"https://example.org/cai/oauth/authorize?x=1",
		"https://claude.com/extra/cai/oauth/authorize?x=1",
		"https://claude.com/cai/oauth/authorize/next?x=1",
		"http://claude.ai/oauth/authorize?x=1",
		"https://claude.ai:90/oauth/authorize?x=1",
		"https://claude.ai@elsewhere.test/oauth/authorize?x=1",
		"https://claude.ai/redirect?x=1",
		"https://claude.ai/oauth/authorize",
	} {
		if claudeAuthorizationURL(invalid) {
			t.Fatalf("accepted %q", invalid)
		}
	}
}
