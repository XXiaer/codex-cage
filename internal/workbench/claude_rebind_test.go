package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRebindClaudeAccountInPlace(t *testing.T) {
	s, list := usageServer(t, 2)
	a := &list.Accounts[0]
	a.Name, a.Label, a.Organization = "work", "Work", "old-org"
	a.BrowserProfile, a.BrowserInstanceID, a.DesktopInstanceID, a.DesktopStatus = true, a.ID, "default", "ready"
	a.HandoffGroup, a.ProfileID = "team", strings.Repeat("c", 24)
	a.Enabled = false
	a.Quota = &claudeQuota{SevenDay: &claudeWindow{UsedPercentage: 100}}
	a.UsageStatus, a.UsageCheckedAt = "reported", time.Now().Unix()
	list.Scheduling.ManualUsageOnly = true
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	next := claudeGuestSnapshot{LoggedIn: true, Email: "new@example.org", Organization: "new-org", Plan: "max"}
	s.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
		if id == a.ProfileID {
			return next, nil
		}
		return claudeGuestSnapshot{}, nil
	}
	s.claudeAccounts.rebindLogin = func(ctx context.Context, guest, expected string) (claudeGuestSnapshot, error) {
		if expected != next.subject() {
			t.Fatal("confirmation for wrong identity")
		}
		return s.probeClaude(ctx, guest)
	}
	if err := s.confirmClaudeLogin(t.Context(), a.ID); err != nil {
		t.Fatal(err)
	}
	post := func(action, identity string, want int) []byte {
		t.Helper()
		body, _ := json.Marshal(claudeAccountInput{ID: a.ID, Action: action, Identity: identity})
		r := request(s, "POST", "/api/claude-accounts", s.origin, string(body), true)
		if r.Code != want {
			t.Fatalf("%s: %d %s", action, r.Code, r.Body.String())
		}
		return r.Body.Bytes()
	}
	var preview struct{ Email, Organization, Identity string }
	if err := json.Unmarshal(post("preview_rebind", "", http.StatusOK), &preview); err != nil || preview.Email != next.Email || preview.Organization != next.Organization || preview.Identity == "" {
		t.Fatal("missing verified preview", err)
	}
	saved := next
	next.Organization = "different"
	post("rebind", preview.Identity, 409)
	next.Email, next.Organization = list.Accounts[1].Email, list.Accounts[1].Organization
	post("preview_rebind", "", 409)
	next = saved
	post("rebind", "", 409)
	current, err := s.loadClaudeAccounts()
	if err != nil || current.find(a.ID).Email != a.Email || current.find(a.ID).Status != "changed" {
		t.Fatal("changed without consent", err)
	}
	use := &hostCLIUse{profile: a.ProfileID}
	s.registerCLIUse(use)
	post("rebind", preview.Identity, 409)
	s.releaseCLIUse(use)
	post("rebind", preview.Identity, 200)
	post("rebind", preview.Identity, 409)
	current, err = s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	got := current.find(a.ID)
	if len(current.Accounts) != 2 || got == nil || got.Name != a.Name || got.Label != a.Label || got.Number != a.Number || got.ProfileID != a.ProfileID || got.DesktopInstanceID != "default" || got.BrowserInstanceID != a.ID || got.Enabled || got.HandoffGroup != "team" {
		t.Fatalf("lost instance settings: %+v", got)
	}
	if got.Rebind == nil || got.Rebind.Desktop != nil {
		t.Fatal("unchecked import scheduled across accounts")
	}
	if got.Status != "ready" || got.subject() != next.subject() || got.Plan != "max" || got.Quota != nil || got.UsageCheckedAt != 0 || got.UsageStatus != "" || got.DesktopStatus == "ready" {
		t.Fatalf("mixed identity: %+v", got)
	}
	for _, foreign := range []claudeSelection{
		{ID: a.ID, GuestID: a.ID, Subject: a.subject()},
		{ID: a.ID, GuestID: a.ProfileID, Subject: list.Accounts[1].subject()},
		{ID: list.Accounts[1].ID, GuestID: a.ProfileID, Subject: a.subject()},
	} {
		if current.resumeSelection(foreign) != foreign {
			t.Fatal("approved history crossed card, profile or identity boundary")
		}
	}
	current.bindDesktop("default", claudeGuestSnapshot{LoggedIn: true, Email: a.Email, Organization: a.Organization})
	if current.desktopOwner("default") != got || len(current.Accounts) != 2 || got.DesktopStatus != "identity_conflict" {
		t.Fatal("old Desktop login moved the instance")
	}
	current.bindDesktop("default", next)
	if got.DesktopStatus != "ready" {
		t.Fatal("Desktop did not recover")
	}
}
