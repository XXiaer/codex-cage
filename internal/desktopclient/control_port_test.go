package desktopclient

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// Reserved or occupied preferred ports must not stop the controller (#179).
func TestListenControllerFallsBackWhenPreferredPortsAreTaken(t *testing.T) {
	var held []net.Listener
	defer func() {
		for _, l := range held {
			l.Close()
		}
	}()
	for port := ControllerFirstPort; port < ControllerFirstPort+ControllerPortCount; port++ {
		l, err := ListenLoopback(port)
		if err != nil {
			continue // Already unavailable, which is the condition under test.
		}
		held = append(held, l)
	}
	profile := t.TempDir()
	first, port, err := ListenController(profile)
	if err != nil {
		t.Fatal(err)
	}
	if port >= ControllerFirstPort && port < ControllerFirstPort+ControllerPortCount {
		t.Fatalf("listener used preferred port %d although all were held", port)
	}
	var record controllerPortRecord
	b, err := os.ReadFile(filepath.Join(profile, "control-port.json"))
	if err != nil || json.Unmarshal(b, &record) != nil || record.Port != port {
		t.Fatalf("fallback port was not remembered: %s %v", b, err)
	}
	first.Close()
	second, again, err := ListenController(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if again != port {
		t.Fatalf("restart moved the origin from port %d to %d", port, again)
	}
}

func TestListenControllerKeepsProfileOriginsWhenStartingInReverseOrder(t *testing.T) {
	firstProfile, secondProfile := t.TempDir(), t.TempDir()
	first, firstPort, err := ListenController(firstProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, secondPort, err := ListenController(secondProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if firstPort == secondPort {
		t.Fatal("controllers shared an origin")
	}
	_ = first.Close()
	_ = second.Close()
	restarted, port, err := ListenController(secondProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if port != secondPort {
		t.Fatalf("starting the second profile first changed its port from %d to %d", secondPort, port)
	}
	restartedFirst, port, err := ListenController(firstProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer restartedFirst.Close()
	if port != firstPort {
		t.Fatalf("starting the first profile second changed its port from %d to %d", firstPort, port)
	}
}
