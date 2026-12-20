package workbench

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

type desktopHistoryImport struct {
	Instance     string `json:"instance"`
	From         string `json:"from"`
	Organization string `json:"organization"`
	To           string `json:"to"`
	Failed       bool   `json:"failed,omitempty"`
}

type claudeRebindHistory struct {
	Desktop            *desktopHistoryImport `json:"desktop,omitempty"`
	Imported           int                   `json:"imported,omitempty"`
	ImportedGeneration int                   `json:"imported_generation,omitempty"`
	GuestID            string                `json:"guest_id"`
	Subjects           []string              `json:"subjects"`
}

func (h *claudeRebindHistory) clearDesktop() {
	h.Desktop, h.Imported, h.ImportedGeneration = nil, 0, 0
}

// The preview is never saved. Identity ties the confirmation to both sides of
// the change and to the exact profile, even if two windows are open.
type claudeReplacement struct {
	ID           string `json:"id"`
	Identity     string `json:"identity"`
	Email        string `json:"email"`
	Organization string `json:"organization"`
	Plan         string `json:"plan,omitempty"`
}

var errRebindChanged = errors.New("账号状态已变化，请重试")
var errRebindDuplicate = errors.New("此账号已绑定其他卡片，请在原卡片重新授权。")

func (list claudeAccountList) replacement(a *claudeAccount, reading claudeGuestSnapshot) (*claudeReplacement, error) {
	old, next := a.subject(), reading.subject()
	if a.Source != "managed" || a.Status != "changed" || old == "" || next == "" || old == next || a.Organization != "" && strings.TrimSpace(reading.Organization) == "" {
		return nil, errRebindChanged
	}
	if list.bySubject(next) != nil {
		return nil, errRebindDuplicate
	}
	token := sha256.Sum256([]byte(strings.Join([]string{a.ID, a.guestID(), a.DesktopInstanceID, old, next}, "\n")))
	return &claudeReplacement{a.ID, fmt.Sprintf("%x", token), reading.email(), strings.TrimSpace(reading.Organization), reading.Plan}, nil
}

func (s *Server) rebindClaudeAccount(parent context.Context, input claudeAccountInput) (*claudeReplacement, error) {
	epoch, ok := s.account.access()
	if !ok {
		return nil, errClaudeAccessLost
	}
	ctx, cancel := context.WithTimeout(parent, claudeAccountProbeTimeout)
	stop := context.AfterFunc(epoch, cancel)
	defer func() { stop(); cancel() }()
	first, err := s.accountForRoute(input.ID)
	if err != nil || first.Source != "managed" || first.Status != "changed" || first.subject() == "" {
		return nil, errRebindChanged
	}
	// Do not hold either admission lock while waiting for the official CLI.
	reading, err := s.probeClaude(ctx, first.guestID())
	if err != nil {
		return nil, &accountProbeError{cause: err}
	}
	list, err := s.lockAccountRoute(ctx, input.ID, false)
	if err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	m := &s.claudeAccounts
	defer m.mu.Unlock()
	a := list.find(input.ID)
	if a == nil || a.guestID() != first.guestID() || a.subject() != first.subject() || m.refreshing[input.ID] != nil {
		return nil, errRebindChanged
	}
	preview, err := list.replacement(a, reading)
	if err != nil || input.Action == "preview_rebind" {
		return preview, err
	}
	if preview.Identity != input.Identity {
		return nil, errRebindChanged
	}
	selection := claudeSelection{ID: a.ID, GuestID: a.guestID()}
	if err := s.checkCLIAccountUse(selection, true); err != nil {
		return nil, err
	}
	if login, err := s.terminals.existingProfileLogin(selection, true); login != nil || err != nil || s.activeAccountRuns()[a.ID] > 0 {
		return nil, errors.New("请先结束此账号的登录或运行中的终端，再更改登录身份")
	}
	// Recheck inside the directory while admission is locked. Private service
	// authorizations stay outside the new login, even on a repeated attempt.
	expected := reading.subject()
	if m.rebindLogin != nil {
		reading, err = m.rebindLogin(ctx, a.guestID(), expected)
	} else {
		reading, err = s.readClaudeGuestReport(ctx, a.guestID(), "exec /usr/local/libexec/claude-account rebind-login "+a.guestID()+" "+expected)
	}
	if err != nil {
		return nil, err
	}
	if reading.subject() != expected {
		return nil, errRebindChanged
	}
	if a.Rebind == nil || a.Rebind.GuestID != a.guestID() {
		a.Rebind = &claudeRebindHistory{GuestID: a.guestID()}
	}
	if !slices.Contains(a.Rebind.Subjects, a.subject()) {
		a.Rebind.Subjects = append(a.Rebind.Subjects, a.subject())
	}
	// An unchecked or superseding change cancels the previous transfer.
	a.Rebind.clearDesktop()
	if input.ImportDesktopHistory && validDesktopInstance(a.DesktopInstanceID) && a.Organization != "" {
		a.Rebind.Desktop = &desktopHistoryImport{Instance: a.DesktopInstanceID, From: a.subject(), Organization: a.Organization, To: expected}
	}
	if strings.EqualFold(a.Label, a.Email) {
		a.Label = preview.Email
	}
	a.Email, a.Organization, a.CodeUnlinked = preview.Email, preview.Organization, false
	a.Quota, a.UsageStatus, a.UsageCheckedAt = nil, "", 0
	if a.DesktopStatus == "ready" {
		a.DesktopStatus = "identity_conflict"
	}
	if err := list.observe(a.ID, reading, time.Now()); err != nil {
		return nil, err
	}
	list.undismissDefault(reading.subject())
	if ctx.Err() != nil || epoch.Err() != nil {
		return nil, errClaudeAccessLost
	}
	if err := s.saveClaudeAccounts(list); err != nil {
		return nil, err
	}
	if m.loginAccount == a.ID || m.loginAccount == "" {
		m.loginNotice = ""
	}
	if m.replacement != nil && m.replacement.ID == a.ID {
		m.replacement = nil
	}
	return preview, nil
}

// Map only saved conversations covered by a confirmed in-place change.
// A launch in flight, another directory or an ordinary login drift must never
// gain this permission. The official CLI still checks the new subject at launch.
func (list claudeAccountList) resumeSelection(saved claudeSelection) claudeSelection {
	a := list.find(saved.ID)
	if a == nil || a.Rebind == nil || a.Source != "managed" || a.guestID() != saved.GuestID || a.Rebind.GuestID != saved.GuestID {
		return saved
	}
	if a.Status == "ready" && !a.CodeUnlinked && validClaudeSubject(saved.Subject) && slices.Contains(a.Rebind.Subjects, saved.Subject) {
		saved.Subject = a.subject()
	}
	return saved
}

// Run only on the original display, and only for this confirmed identity pair.
// The guest also checks the live Desktop login and Code profile before writing.
func (s *Server) importDesktopHistory(ctx context.Context, a *claudeAccount, instance string, observation desktopObservation, loginChanged bool) bool {
	login := observation.Identity
	if a == nil || a.Rebind == nil || a.Rebind.Desktop == nil || a.Rebind.GuestID != a.guestID() ||
		a.DesktopInstanceID != instance || !validDesktopInstance(instance) || observation.BrowserOnly ||
		a.Status != "ready" || a.DesktopStatus != "ready" || login == nil || !login.LoggedIn {
		return false
	}
	task := a.Rebind.Desktop
	if task.Instance != instance || login.subject() != task.To || a.subject() != task.To || !slices.Contains(a.Rebind.Subjects, task.From) || task.Failed && !loginChanged {
		return false
	}
	cmd := "exec /usr/bin/python3 -I -c " + shellescape.Quote(cage.DesktopHistoryScript())
	for _, arg := range []string{instance, a.guestID(), task.From, task.Organization, task.To} {
		cmd += " " + shellescape.Quote(arg)
	}
	data, err := s.guest(ctx, cmd)
	count, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || parseErr != nil || count < 0 {
		task.Failed = true
	} else {
		a.Rebind.Imported, a.Rebind.Desktop = count, nil
		a.Rebind.ImportedGeneration = observation.Generation
	}
	return true
}
