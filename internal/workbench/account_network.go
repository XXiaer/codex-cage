package workbench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"
)

var (
	errUnsupportedAccountNetwork = errors.New("当前环境不支持这个账号出口")
	errAccountRouteFailed        = errors.New("账号专属网络启动失败，已阻止回落到环境出口")
)

type accountRouteError struct {
	message string
	cause   error
}

func (e *accountRouteError) Error() string { return e.message }
func (e *accountRouteError) Unwrap() error { return e.cause }
func (e *accountRouteError) Is(target error) bool {
	return target == errAccountRouteFailed
}

type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rem := b.max - b.buf.Len(); rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// accountNetworkBridge bridges an authenticated loopback TCP listener to a
// local Unix domain socket on Windows, where Win32-OpenSSH cannot dial local
// AF_UNIX sockets in -R reverse forwards. Every connection must present the
// per-link bearer token in Proxy-Authorization before any bytes reach target.
type accountNetworkBridge struct {
	ln    net.Listener
	token string
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func startAccountNetworkBridge(target string) (*accountNetworkBridge, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b := &accountNetworkBridge{
		ln:    ln,
		token: randomToken(),
		conns: map[net.Conn]struct{}{},
	}
	go b.serve(target)
	return b, nil
}

func (b *accountNetworkBridge) addr() string { return b.ln.Addr().String() }

func (b *accountNetworkBridge) close() {
	_ = b.ln.Close()
	b.mu.Lock()
	for c := range b.conns {
		_ = c.Close()
	}
	b.mu.Unlock()
}

func (b *accountNetworkBridge) track(c net.Conn) {
	b.mu.Lock()
	b.conns[c] = struct{}{}
	b.mu.Unlock()
}

func (b *accountNetworkBridge) untrack(c net.Conn) {
	b.mu.Lock()
	delete(b.conns, c)
	b.mu.Unlock()
}

func (b *accountNetworkBridge) serve(target string) {
	for {
		client, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.track(client)
		go func(c net.Conn) {
			defer func() {
				b.untrack(c)
				_ = c.Close()
			}()
			b.handle(c, target)
		}(client)
	}
}

func (b *accountNetworkBridge) handle(client net.Conn, target string) {
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReaderSize(client, 8192)
	var cleaned bytes.Buffer
	total := 0
	authorized := false
	wantHeader := "Bearer " + b.token
	for i := 0; ; i++ {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return
		}
		total += len(line)
		if total > 4096 {
			return
		}
		trimmed := strings.TrimRight(string(line), "\r\n")
		if trimmed == "" {
			cleaned.Write(line)
			break
		}
		if i > 0 {
			if colon := strings.IndexByte(trimmed, ':'); colon > 0 && strings.EqualFold(strings.TrimSpace(trimmed[:colon]), "Proxy-Authorization") {
				got := strings.TrimSpace(trimmed[colon+1:])
				if subtle.ConstantTimeCompare([]byte(got), []byte(wantHeader)) == 1 {
					authorized = true
				}
				continue
			}
		}
		cleaned.Write(line)
	}
	if !authorized {
		_, _ = client.Write([]byte("HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n"))
		return
	}
	_ = client.SetReadDeadline(time.Time{})
	upstream, err := net.DialTimeout("unix", target, 5*time.Second)
	if err != nil {
		_, _ = client.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n"))
		return
	}
	b.track(upstream)
	defer func() {
		b.untrack(upstream)
		_ = upstream.Close()
	}()
	if _, err := upstream.Write(cleaned.Bytes()); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, reader)
		if cw, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, upstream)
	if cw, ok := client.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	<-done
}

func sanitizeAccountNetworkStderr(raw string) string {
	lines := strings.FieldsFunc(raw, func(r rune) bool { return r == '\r' || r == '\n' })
	var kept []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Keep short diagnostic lines; avoid echoing full filesystem paths or tokens.
		if len(line) > 160 {
			line = line[:160] + "..."
		}
		kept = append(kept, line)
		if len(kept) >= 4 {
			break
		}
	}
	return strings.Join(kept, " | ")
}

func (s *Server) accountForRoute(id string) (claudeAccount, error) {
	if id == "" {
		return claudeAccount{}, nil
	}
	s.claudeAccounts.mu.Lock()
	defer s.claudeAccounts.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return claudeAccount{}, err
	}
	a := list.find(id)
	if a == nil {
		if list.PendingLogin != id {
			return claudeAccount{}, errors.New("账号记录已变化，请重新选择账号")
		}
		return claudeAccount{ID: id}, nil
	}
	return *a, nil
}

// Bind login URLs to the account browser without changing the environment network.
func (s *Server) routeAccountCommand(ctx context.Context, id, command string) (string, error) {
	a, err := s.accountForRoute(id)
	if err != nil {
		return "", err
	}
	if !a.BrowserProfile && a.Source != "" && s.accountDesktopsSupported() {
		a, err = s.prepareAccountBrowser(a.ID, a.guestID())
		if err != nil {
			return "", err
		}
	}
	if a.BrowserProfile {
		command = "export LOGIN_OWNER=" + a.BrowserInstanceID + " ACCOUNT_BROWSER=" + accountBrowserOpener + "; " + command
	} else if a.Source != "" {
		command = "export LOGIN_OWNER=" + a.ID + "; " + command
	}
	return command, nil
}

func accountTimezoneEnvironment(tz string) string {
	return `environment=/etc/workbench/environment
if [ ! -f "$environment" ] && [ -f /etc/claude-cage/environment ]; then
  environment=/etc/claude-cage/environment
fi
if [ -f "$environment" ] && account_environment=$(mktemp /run/account-environment.XXXXXX); then
  { grep -v '^TZ=' "$environment" || [ $? -eq 1 ]; } >"$account_environment" &&
    printf 'TZ=%s\n' ` + shellescape.Quote(tz) + ` >>"$account_environment" &&
    chown --reference="$environment" "$account_environment" &&
    chmod --reference="$environment" "$account_environment" &&
    mount --bind "$account_environment" "$environment" || true
  rm -f "$account_environment"
fi
unset environment account_environment`
}

const accountNamespaceMaskSockets = `set -eu
mount --make-rprivate /
for endpoint in /run/systemd/resolve/io.systemd.Resolve /run/nscd/socket /run/dbus/system_bus_socket; do
  if [ -S "$endpoint" ]; then mount --bind /dev/null "$endpoint"; fi
done`

const accountNamespaceRunPayload = `script=$ROUTE_COMMAND; unset ROUTE_COMMAND SUDO_COMMAND SUDO_UID SUDO_GID SUDO_USER; exec /bin/bash -c "$script"`

// No shell supplied by the caller runs before setpriv drops root privileges.
// Used for persistent root-owned account namespaces (`ip netns exec net-<id>`)
// which inherently require passwordless sudo / CAP_SYS_ADMIN in the guest.
// setup runs as root inside the new namespace before privileges are dropped.
func wrapAccountNamespace(namespace, setup, command string) string {
	if setup != "" {
		setup += "\n"
	}
	enter := accountNamespaceMaskSockets + "\n" + setup + `exec setpriv --reuid="$SUDO_UID" --regid="$SUDO_GID" --init-groups /bin/bash -c '` + accountNamespaceRunPayload + `'`
	return "exec env ROUTE_COMMAND=" + shellescape.Quote(command) + " sudo -n --preserve-env=ROUTE_COMMAND,HOME,USER,LOGNAME,TERM " + namespace + " /bin/bash -c " + shellescape.Quote(enter)
}

// wrapOfflineAccountNamespace isolates local identity discovery in an empty
// network namespace and private mount namespace (masking host resolver/IPC
// sockets) without sending traffic. It prefers privileged `unshare -nm`
// (dropping back to the invoking UID via setpriv) when available, and falls
// back to unprivileged `unshare -Urnm` without setpriv in non-root guests
// where `unshare -nm` returns EPERM (#814). It never falls back to running
// unisolated.
func wrapOfflineAccountNamespace(command string) string {
	enterPrivileged := accountNamespaceMaskSockets + "\n" + `exec setpriv --reuid="$SUDO_UID" --regid="$SUDO_GID" --init-groups /bin/bash -c '` + accountNamespaceRunPayload + `'`
	enterDirect := accountNamespaceMaskSockets + "\n" + accountNamespaceRunPayload
	probePrivileged := `set -eu; mount --make-rprivate /; exec setpriv --reuid="$SUDO_UID" --regid="$SUDO_GID" --init-groups true`
	return "ROUTE_COMMAND=" + shellescape.Quote(command) + "; export ROUTE_COMMAND\n" +
		"if [ \"$(id -u)\" -eq 0 ] && unshare -nm /bin/bash -c 'set -eu; mount --make-rprivate /' 2>/dev/null; then\n" +
		"  exec unshare -nm /bin/bash -c " + shellescape.Quote(enterDirect) + "\n" +
		"fi\n" +
		"if command -v sudo >/dev/null 2>&1 && sudo -n --preserve-env=ROUTE_COMMAND,HOME,USER,LOGNAME,TERM unshare -nm /bin/bash -c " + shellescape.Quote(probePrivileged) + " 2>/dev/null; then\n" +
		"  exec sudo -n --preserve-env=ROUTE_COMMAND,HOME,USER,LOGNAME,TERM unshare -nm /bin/bash -c " + shellescape.Quote(enterPrivileged) + "\n" +
		"fi\n" +
		"exec unshare -Urnm /bin/bash -c " + shellescape.Quote(enterDirect)
}

func (s *Server) accountDesktopsStopped(ctx context.Context, list *claudeAccountList, a *claudeAccount) (bool, error) {
	id := a.DesktopInstanceID
	if id == "" {
		id = a.ID // Directories created by earlier workbenches.
	}
	units := []string{"desktop-" + id + ".service"}
	if id == "default" {
		units[0] = "desktop-session.service"
	} else if list.RestoredDefault != nil && list.RestoredDefault.AccountID == a.ID {
		units = append(units, "desktop-session.service")
	}
	if a.BrowserProfile && a.BrowserInstanceID != id {
		units = append(units, "desktop-"+a.BrowserInstanceID+".service")
	}
	for _, unit := range units {
		state, err := s.guest(ctx, "systemctl show --property=ActiveState --value "+unit)
		if err != nil {
			return false, err
		}
		switch strings.TrimSpace(string(state)) {
		case "inactive", "failed":
		default:
			return false, nil
		}
	}
	return true, nil
}

func (s *Server) checkAccountNetworkIdle(ctx context.Context, id, probeErrMsg, busyErrMsg string) error {
	ns := "net-" + id
	pids, err := s.guest(ctx, "if test -e /run/netns/"+ns+"; then sudo ip netns pids "+ns+"; fi")
	if err != nil {
		return errors.New(probeErrMsg)
	}
	if strings.TrimSpace(string(pids)) != "" {
		return errors.New(busyErrMsg)
	}
	return nil
}
