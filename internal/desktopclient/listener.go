package desktopclient

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// Listener owns the loopback address and exclusive profile lock until the
// service and all its cleanup have returned.
type Listener struct {
	Profile, ConfigPath, Executable, Origin, Token, Session string
	listener                                                net.Listener
	port                                                    int
	store                                                   *diagnostics.Store
}

func WithListener(configPath string, run func(*Listener) error) error {
	return withListener(configPath, filepath.Dir(configPath), run)
}

func withListener(configPath, logProfile string, run func(*Listener) error) error {
	store := diagnostics.New(logProfile)
	diagnostics.SetDefault(store)
	if err := store.Clean(); err != nil {
		return err
	}

	diagnostics.Log("info", "controller", "service starting")
	defer func() { diagnostics.Log("info", "controller", "service stopped") }()
	profile := filepath.Dir(configPath)
	if err := host.EnsurePrivateDir(profile); err != nil {
		return err
	}
	lock, err := OpenControllerLock(profile, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = WaitForControllerProbe(func() error { return LockController(lock) }, ControllerLockContended); err != nil {
		if ControllerLockContended(err) {
			return errors.New("此配置已有工作台服务正在运行")
		}
		return fmt.Errorf("无法锁定工作台控制文件: %w", err)
	}
	if err := host.ProtectFile(lock.Name()); err != nil {
		return err
	}
	// Holding the lock proves any connection record belongs to a controller
	// that exited uncleanly. Remove it before listening: a caller that sees
	// the lock held would otherwise send that controller's token to this
	// listener and treat the 401 as an unauthenticated live owner.
	if err := RemoveStaleControlRecord(profile); err != nil {
		return err
	}
	exe, err := host.Executable()
	if err != nil {
		return err
	}
	listener, port, err := ListenController(profile)
	if err != nil {
		diagnostics.Log("error", "controller", err.Error())
		return err
	}
	defer listener.Close()
	return run(&Listener{
		Profile: profile, ConfigPath: configPath, Executable: exe, Origin: fmt.Sprintf("http://localhost:%d", port),
		Token: RandomToken(), Session: RandomToken(), listener: listener, port: port, store: store,
	})
}

// Publish runs after the owning service's initialization. A workload removes
// its record after closing its resources, a client on return from Serve.
func (l *Listener) Publish() (ControllerIdentity, error) {
	identity, err := CurrentController()
	if err != nil {
		return ControllerIdentity{}, err
	}
	if err = WritePrivate(filepath.Join(l.Profile, "control.json"), ControlFile{Port: l.port, Token: l.Token, PID: os.Getpid(), Controller: identity}); err != nil {
		return ControllerIdentity{}, err
	}
	return identity, nil
}

// Serve installs the same shutdown function for handoff, OS signals and the
// optional native-window owner watcher before accepting the first request.
func (l *Listener) Serve(handler func(shutdown func()) http.Handler, beginClose func(), watch func(<-chan struct{})) error {
	serverErrors := l.store.Stream("http", "error")
	defer serverErrors.Close()
	server := &http.Server{ErrorLog: log.New(serverErrors, "", 0), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	defer server.Close()
	shutdownDone := make(chan struct{})
	var shutdownOnce sync.Once
	shutdown := func() {
		shutdownOnce.Do(func() {
			defer close(shutdownDone)
			beginClose()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = server.Shutdown(ctx)
			_ = server.Close()
		})
	}
	server.Handler = handler(shutdown)
	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	serveDone := make(chan struct{})
	defer close(serveDone)
	if watch != nil {
		go watch(serveDone)
	}
	go func() {
		select {
		case <-signals.Done():
			shutdown()
		case <-serveDone:
		}
	}()
	err := server.Serve(l.listener)
	if errors.Is(err, http.ErrServerClosed) {
		<-shutdownDone
		return nil
	}
	return err
}
