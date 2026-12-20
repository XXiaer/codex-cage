package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestAccountBrowserCanBeCreatedBeforeLogin(t *testing.T) {
	s := testServer(t)
	const endpoint = "/api/claude-account-browsers"
	if response := request(s, "POST", endpoint, "https://example.org", `{"label":"待核验"}`, true); response.Code != http.StatusForbidden {
		t.Fatalf("cross-origin browser profile creation: %d", response.Code)
	}
	if response := request(s, "POST", endpoint, s.origin, `{"restore":true}`, true); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "restore") {
		t.Fatalf("expected unsupported restore field, got %d: %s", response.Code, response.Body.String())
	}
	var profiles []desktopEntry
	for _, label := range []string{"工作", "个人"} {
		response := request(s, "POST", endpoint, s.origin, `{"label":"`+label+`"}`, true)
		var entry desktopEntry
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &entry) != nil {
			t.Fatalf("cannot create browser profile: %d", response.Code)
		}
		if !entry.BrowserProfile || entry.AccountBound || entry.Label != label || entry.Number == 0 || entry.AccountID != entry.ID {
			t.Fatal("browser profile was not saved as a named, unbound account")
		}
		profiles = append(profiles, entry)
	}
	if profiles[0].ID == profiles[1].ID || profiles[0].Number == profiles[1].Number {
		t.Fatal("two account browsers share a profile ID or account number")
	}
	list, err := s.loadClaudeAccounts()
	if err != nil || len(list.Accounts) != 2 || list.PendingLogin != "" {
		t.Fatal("persistent browser drafts must not rely on the active login slot")
	}
	for _, entry := range profiles {
		a := list.find(entry.AccountID)
		if a == nil || a.DesktopInstanceID != entry.ID || a.BrowserInstanceID != entry.ID || a.guestID() != entry.AccountID {
			t.Fatal("account did not reserve its own Desktop, browser and Code home before login")
		}
	}
	selection, err := s.selectClaudeAccount("auto", false, "")
	if err != nil || selection.ID != "" {
		t.Fatal("unbound browser drafts changed the default Code launch")
	}
	account := list.find(profiles[0].ID)
	if account == nil || account.Enabled || account.guestID() != profiles[0].ID {
		t.Fatal("an unverified account became eligible for scheduling or lost its guest profile")
	}
	command, err := s.routeAccountCommand(context.Background(), account.ID, "true")
	if err != nil || !strings.Contains(command, "ACCOUNT_BROWSER="+accountBrowserOpener) ||
		!strings.Contains(command, "LOGIN_OWNER="+profiles[0].ID) {
		t.Fatal("unbound Code authentication did not select the permanent browser")
	}
}

func TestAccountBrowserBindingPreservesExitAndProfile(t *testing.T) {
	s := testServer(t)
	id, node, otherID := strings.Repeat("a", 24), strings.Repeat("b", 24), strings.Repeat("c", 24)
	browser := claudeAccount{ID: id, Source: "managed", BrowserProfile: true, DesktopInstanceID: id, ProxyNodeID: node, Label: "工作"}
	other := claudeAccount{ID: otherID, Source: "managed", Email: "other@example.org", Organization: "example"}
	list := claudeAccountList{Accounts: []claudeAccount{browser, other}}
	duplicate := claudeGuestSnapshot{LoggedIn: true, Email: other.Email, Organization: other.Organization}
	if _, err := s.archiveCodeReading(context.Background(), &list, id, duplicate); !errors.Is(err, errAccountBrowserIdentity) {
		t.Fatal("Code accepted another account's identity in this browser")
	}
	if changed, dest, restart := list.bindDesktop(id, duplicate); !changed || dest != id || restart || list.Accounts[0].DesktopStatus != "identity_conflict" {
		t.Fatal("Desktop login conflict moved or restarted the account browser")
	}
	snapshot := claudeGuestSnapshot{LoggedIn: true, Email: "work@example.org", Organization: "example"}
	if changed, dest, restart := list.bindDesktop(id, snapshot); !changed || dest != id || restart {
		t.Fatal("Desktop login did not bind the existing profile in place")
	}
	if err := s.archiveDefaultIfAvailable(t.Context(), &list, snapshot, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	list, err := s.loadClaudeAccounts()
	if err != nil || list.find(id) == nil || !list.find(id).CodeUnlinked || list.find(id).guestID() != id {
		t.Fatalf("default login discovery displaced the independent Code profile: %v", err)
	}
	if _, err := s.archiveCodeReading(t.Context(), &list, otherID, snapshot); err == nil {
		t.Fatal("another guest's Code login took over the independent profile")
	}
	selected, err := s.archiveCodeReading(context.Background(), &list, id, snapshot)
	if err != nil || selected.ID != id || selected.GuestID != id {
		t.Fatal("Code login did not use the account already bound by Desktop")
	}
	saved, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	got := saved.find(id)
	if got == nil || got.Email != snapshot.Email || got.CodeUnlinked || !got.BrowserProfile ||
		got.ProxyNodeID != node || got.DesktopInstanceID != id || got.Label != browser.Label {
		t.Fatal("binding changed the saved Chromium directory, name or exit")
	}
}

func TestBrowserSurvivesDesktopRemovalAndRecreation(t *testing.T) {
	s := testServer(t)
	id, instance := strings.Repeat("a", 24), strings.Repeat("b", 24)
	list := claudeAccountList{Accounts: []claudeAccount{{ID: id, Source: "managed", BrowserProfile: true, DesktopInstanceID: instance}}}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	list, err := s.loadClaudeAccounts()
	if err != nil || !list.deleteDesktop(instance) {
		t.Fatal(err)
	}
	if err = s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	list, err = s.loadClaudeAccounts()
	if err != nil || list.hasDesktop(instance) || !list.find(id).BrowserProfile {
		t.Fatal("deleting Desktop removed the account's browser", err)
	}
	command, err := s.routeAccountCommand(t.Context(), id, "true")
	if err != nil || !strings.Contains(command, "LOGIN_OWNER="+instance) {
		t.Fatal("Code lost its original browser after deleting Desktop", err)
	}
	entry, err := list.createDesktop(id)
	if err != nil || entry.ID != instance || !entry.BrowserProfile {
		t.Fatal("recreated Desktop lost the original browser", err)
	}
}

func TestCodeLoginReservesIndependentBrowsersAndRecoversAfterRestart(t *testing.T) {
	s := testServer(t)
	var ids []string
	for range 2 {
		selection, err := s.selectClaudeAccount("", true, "")
		if err != nil {
			t.Fatal(err)
		}
		a, err := s.prepareAccountBrowser(selection.ID, selection.GuestID)
		if err != nil || !a.browserDraft() || a.BrowserInstanceID != selection.ID || a.DesktopInstanceID != "" {
			t.Fatal("new Code login did not reserve its own browser", err)
		}
		ids = append(ids, a.ID)
	}
	list, err := s.loadClaudeAccounts()
	if err != nil || ids[0] == ids[1] || list.PendingLogin != "" || list.desktopCount() != 1 {
		t.Fatal("independent logins shared a pending slot or created numbered Desktops", err)
	}
	s.ready = true
	s.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
		if id != ids[0] {
			t.Error("probed another profile")
		}
		return claudeGuestSnapshot{LoggedIn: true, Email: "team@example.org", Organization: "team"}, nil
	}
	s.pollClaudeAccounts(list)
	s.activities.Wait()
	list, err = s.loadClaudeAccounts()
	if err != nil || list.find(ids[0]).Status != "ready" || list.find(ids[0]).DesktopInstanceID != ids[0] || !list.find(ids[1]).browserDraft() {
		t.Fatal("restart failed to recover the verified identity in its own browser", err)
	}
	if name := list.find(ids[0]).Name; name == "" || name == "待登录账号" {
		t.Fatalf("verified account still presented as awaiting login in its CLI command: %q", name)
	}
	list.find(ids[1]).BrowserInstanceID = ids[0]
	if list.validateDesktopBindings() == nil {
		t.Fatal("two accounts could claim the same browser")
	}
}

func TestAccountBrowserLifecycleDoesNotRemoveDesktopOrReassignCode(t *testing.T) {
	s := testServer(t)
	const endpoint = "/api/claude-account-browsers"
	var first, other desktopEntry
	for _, dest := range []*desktopEntry{&first, &other} {
		r := request(s, "POST", endpoint, s.origin, `{"label":"工作"}`, true)
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), dest) != nil {
			t.Fatal(r.Code)
		}
	}
	rename := request(s, "POST", "/api/desktop-instances/"+first.ID+"/metadata", s.origin, `{"browser":true,"label":"研究"}`, true)
	if rename.Code != 200 || !strings.Contains(rename.Body.String(), `"browser_label":"研究"`) {
		t.Fatal("browser rename failed", rename.Code)
	}
	if r := request(s, "DELETE", endpoint+"/"+first.ID, s.origin, "", true); r.Code != 200 {
		t.Fatal("browser removal failed", r.Code)
	}
	list, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if a := list.find(first.AccountID); a == nil || a.guestID() != first.AccountID || list.desktopOwner(first.ID) != a || list.desktopEntry(first.ID).Label != "工作" || list.desktopEntry(first.ID).BrowserProfile || !list.desktopEntry(other.ID).BrowserProfile {
		t.Fatal("removing the browser changed the Desktop, Code home or another browser")
	}
	if next, err := s.browserForLink(""); err != nil || next.BrowserInstanceID != other.ID {
		t.Fatal("a public link resurrected a removed browser", err)
	}
	r := request(s, "POST", endpoint, s.origin, `{"account_id":"`+first.AccountID+`"}`, true)
	var got desktopEntry
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &got) != nil || got.ID != first.ID || !got.BrowserProfile || got.AccountID != first.AccountID {
		t.Fatal("restored a different account browser")
	}
}

func TestExistingAccountBrowsersGainDesktopsWithoutRecreatingRemovedOnes(t *testing.T) {
	a, b, profile := strings.Repeat("a", 24), strings.Repeat("b", 24), strings.Repeat("c", 24)
	list := claudeAccountList{Accounts: []claudeAccount{
		{ID: a, Source: "managed", Label: "研究", BrowserProfile: true, BrowserInstanceID: profile, ProfileID: strings.Repeat("d", 24)},
		{ID: b, Source: "managed", Label: "个人", Email: "personal@example.org", BrowserProfile: true, BrowserInstanceID: b},
	}}
	before := list.Accounts[0].guestID()
	if !list.migrateDesktopInstances(nil) || list.desktopOwner(profile) != list.find(a) || list.desktopOwner(b) != list.find(b) || list.find(a).guestID() != before {
		t.Fatal("older account browsers did not retain their original display and Code directory")
	}
	if !list.deleteDesktop(profile) || list.migrateDesktopInstances(map[string]desktopObservation{profile: {}}) || list.hasDesktop(profile) || !list.desktopEntry(profile).BrowserProfile {
		t.Fatal("refresh recreated a removed Desktop or lost its browser")
	}
}

func TestLegacyNodeDoesNotRouteAccountApps(t *testing.T) {
	s := testServer(t)
	id, node := strings.Repeat("a", 24), strings.Repeat("b", 24)
	a := claudeAccount{ID: id, Label: "工作", Source: "managed", BrowserProfile: true, BrowserInstanceID: id, DesktopInstanceID: "default", ProxyNodeID: node}
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{a}}); err != nil {
		t.Fatal(err)
	}
	if s.accountNetworksSupported() {
		t.Error("workbench still advertises account-specific routes")
	}
	cmd, err := s.routeAccountCommand(t.Context(), id, "true")
	if err != nil || !strings.Contains(cmd, "LOGIN_OWNER="+id) || strings.Contains(cmd, "netns") || strings.Contains(cmd, "account-routes") {
		t.Error("Code did not use shared egress and its own browser", err)
	}
	scope, err := s.defaultDesktopScope(t.Context())
	if err != nil || !strings.Contains(scope, id+" shared "+id) || strings.Contains(scope, "NetworkNamespacePath") {
		t.Error("default Desktop did not inherit the environment network", err)
	}
	r := request(s, "POST", "/api/desktop-instances/"+id+"/browser-ip", s.origin, "{}", true)
	if r.Code != 404 {
		t.Errorf("obsolete browser IP action still reachable: %d", r.Code)
	}
	r = request(s, "POST", "/api/desktop-instances/"+id+"/metadata", s.origin, `{"browser":true,"label":"研究"}`, true)
	list, err := s.loadClaudeAccounts()
	if err != nil || r.Code != 200 || list.find(id).ProxyNodeID != node || list.find(id).BrowserLabel != "研究" {
		t.Fatal("saving browser metadata discarded old node or account binding", err)
	}
}

func TestLegacyManualNetworkDoesNotBlockBrowser(t *testing.T) {
	s := testServer(t)
	id := strings.Repeat("d", 24)
	a := claudeAccount{ID: id, Source: "managed", Label: "研发", DesktopDedicatedNetwork: true}
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{a}}); err != nil {
		t.Fatal(err)
	}
	r := request(s, "POST", "/api/claude-account-browsers", s.origin, `{"account_id":"`+id+`"}`, true)
	if r.Code != 200 || strings.Contains(r.Body.String(), "dedicated_network") {
		t.Fatalf("attach browser: %d %s", r.Code, r.Body.String())
	}
	view, list, err := s.claudePanelView(t.Context())
	if err != nil || len(view.Accounts) != 1 || !view.Accounts[0].BrowserProfile || view.Accounts[0].DesktopDedicatedNetwork || !list.find(id).DesktopDedicatedNetwork {
		t.Fatal("manual network should be archived only, without blocking browser attachment", err)
	}
}

func TestPassiveLoginKeepsSingleBrowser(t *testing.T) {
	s := testServer(t)
	login := claudeGuestSnapshot{LoggedIn: true, Email: "one@example.org", Organization: "personal"}
	observed := map[string]desktopObservation{"default": {Running: true, Identity: &login}}
	for range 2 {
		if err := s.reconcileDesktops(t.Context(), observed); err != nil {
			t.Fatal(err)
		}
	}
	browserRows := func() []desktopEntry {
		t.Helper()
		r := request(s, "GET", "/api/desktop-instances", "", "", true)
		if r.Code != http.StatusOK {
			t.Fatal(r.Code, r.Body)
		}
		node, err := exec.LookPath("node")
		if err != nil {
			t.Skip("checking the sidebar against the desktop catalog requires Node.js")
		}
		cmd := exec.CommandContext(t.Context(), node, "--input-type=module", "-e", `
import { readFileSync } from "node:fs";
import { accountBrowsers } from "../../ui/src/account-desktop-state.mjs";
console.log(JSON.stringify(accountBrowsers(JSON.parse(readFileSync(0, "utf8")))));
`)
		cmd.Stdin = r.Body
		data, err := cmd.CombinedOutput()
		var rows []desktopEntry
		if err != nil || json.Unmarshal(data, &rows) != nil {
			t.Fatalf("read browser choices: %v %s", err, data)
		}
		return rows
	}
	list, err := s.loadClaudeAccounts()
	if err != nil || len(list.Accounts) != 1 || !list.Accounts[0].CodeUnlinked || list.Accounts[0].Enabled {
		t.Fatal("Desktop login should register once without authorizing Code", err)
	}
	id := list.Accounts[0].ID
	if rows := browserRows(); len(rows) != 1 || rows[0].AccountID != id {
		t.Error("discovered account missing from browser list", rows)
	}
	if err := list.observeDefault(login, time.Now()); err != nil {
		t.Fatal(err)
	}
	// File-backed Code logins can be archived under a different directory ID.
	list.Accounts[0].Source, list.Accounts[0].ProfileID = "managed", strings.Repeat("c", 24)
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	if _, err := s.routeAccountCommand(t.Context(), id, "true"); err != nil {
		t.Fatal(err)
	}
	list, err = s.loadClaudeAccounts()
	if err != nil || len(list.Accounts) != 1 || !list.Accounts[0].BrowserProfile || list.Accounts[0].DesktopInstanceID != "default" || list.Accounts[0].CodeUnlinked {
		t.Fatal("Code must reserve a browser without replacing the original Desktop", err)
	}
	r := request(s, "POST", "/api/claude-account-browsers", s.origin, `{"label":"Work"}`, true)
	if rows := browserRows(); r.Code != 200 || len(rows) != 2 || rows[0].AccountID != id || !rows[1].BrowserProfile || rows[1].AccountID == id {
		t.Fatal("multiple accounts must keep independent browser routing", rows)
	}
}

func TestFirstBrowserPersistsThroughBinding(t *testing.T) {
	for _, named := range []bool{false, true} {
		s := testServer(t)
		register := func(body string) desktopEntry {
			t.Helper()
			w := request(s, "POST", "/api/claude-account-browsers", s.origin, body, true)
			var entry desktopEntry
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &entry) != nil || !entry.BrowserProfile {
				t.Fatalf("browser registration: %d %s", w.Code, w.Body.String())
			}
			return entry
		}
		first := register("{}")
		if !validClaudeID(first.ID) || first.AccountID != "" || !first.BrowserStandalone || register("{}").ID != first.ID {
			t.Fatal("opening a browser created a Claude account or changed its profile")
		}
		if named {
			if bound := register(`{"label":"工作"}`); bound.ID != first.ID || bound.AccountID == "" {
				t.Fatal("first named login lost its open tabs")
			}
		} else {
			sel, err := s.selectClaudeAccount("", true, "")
			if err != nil {
				t.Fatal(err)
			}
			bound, err := s.prepareAccountBrowser(sel.ID, sel.GuestID)
			if err != nil || bound.BrowserInstanceID != first.ID {
				t.Fatal("first Code login lost its browser", err)
			}
		}
		second := register(`{"label":"个人"}`)
		if second.ID == first.ID || register("{}").ID != first.ID {
			t.Fatal("adding another account changed the destination of public links")
		}
		list, err := s.loadClaudeAccounts()
		if err != nil || len(list.Accounts) != 2 {
			t.Fatal("unexpected accounts after restart", err)
		}
	}
}

type browserDelivery struct{ account, display, url string }

func captureBrowserLinks(t *testing.T, s *Server) <-chan browserDelivery {
	t.Helper()
	links := make(chan browserDelivery, 4)
	s.desktopAction = func(_ context.Context, id string, a claudeAccount, action string) error {
		if action != "browser" || id != a.BrowserInstanceID || !a.hasBrowser() {
			return errors.New("incorrect display")
		}
		return nil
	}
	s.browserDelivery = func(_ context.Context, a claudeAccount, url string) error {
		links <- browserDelivery{a.ID, a.BrowserInstanceID, url}
		return nil
	}
	return links
}

func TestPublicLinksUseFirstDisplayAndDoNotClaimOldLogins(t *testing.T) {
	s := testServer(t)
	s.ready = true
	links := captureBrowserLinks(t, s)
	first := claudeAccount{ID: strings.Repeat("a", 24), BrowserProfile: true, BrowserInstanceID: strings.Repeat("d", 24), Email: "first@example.org"}
	second := claudeAccount{ID: strings.Repeat("b", 24), BrowserProfile: true, BrowserInstanceID: strings.Repeat("c", 24), Email: "second@example.org"}
	for _, accounts := range [][]claudeAccount{{first, second}, {second}} {
		if err := s.saveClaudeAccounts(claudeAccountList{Accounts: accounts}); err != nil {
			t.Fatal(err)
		}
		const address = "https://ip.net.coffee/claude/"
		w := request(s, "POST", "/api/browser/new", s.origin, `{"url":"`+address+`"}`, true)
		if w.Code != 200 || !strings.Contains(w.Body.String(), accounts[0].BrowserInstanceID) || len(links) != 1 {
			t.Fatal(w.Code, w.Body.String())
		}
		if got := <-links; got != (browserDelivery{accounts[0].ID, accounts[0].BrowserInstanceID, address}) {
			t.Fatal(got)
		}
	}
}
