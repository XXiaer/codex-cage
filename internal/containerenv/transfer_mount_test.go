package containerenv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func TestContainerRecoveryRequiresMissingWorkerAndVerifiedIsolation(t *testing.T) {
	r := newRuntime(t.TempDir(), fixtureConfig())
	ctx := t.Context()
	state := State{Exists: true, Running: true, ResourcesVerified: true, MountsReady: true}
	if !r.NeedsNetworkRecovery(ctx, state) {
		t.Fatal("startup interrupted before recording the network cannot be retried")
	}
	for _, change := range []func(*State){
		func(s *State) { s.Running = false },
		func(s *State) { s.MountsReady = false },
		func(s *State) { s.ResourcesVerified = false },
		func(s *State) { s.Ready = true },
	} {
		other := state
		change(&other)
		if r.NeedsNetworkRecovery(ctx, other) {
			t.Fatalf("tried to replace a live or unverified environment: %+v", other)
		}
	}
	for _, file := range []string{"network.json", "cage-running.json", "cage-gate.json"} {
		path := filepath.Join(r.InstanceDir(), file)
		if err := writePrivateJSON(path, struct{}{}); err != nil {
			t.Fatal(err)
		}
		if r.NeedsNetworkRecovery(ctx, state) {
			t.Fatalf("invalid %s treated as missing", file)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	cfg := cage.DefaultConfig()
	configPath := filepath.Join(r.profile, "config.json")
	if err := writePrivateJSON(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	gate, err := cage.NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := cage.StartGateControl(configPath, r.InstanceDir(), gate)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if r.NeedsNetworkRecovery(ctx, state) {
		t.Fatal("would replace a live network controller")
	}
	stop()
	if !r.NeedsNetworkRecovery(ctx, state) {
		t.Fatal("cleaned up worker with an old control socket cannot reconnect")
	}
	if gate.Status().Mode != cage.GateClosed {
		t.Fatal("recovery check opened the gate")
	}
}

func TestNetworkRecordRejectsStaleTransferRootBeforeConnecting(t *testing.T) {
	r := newRuntime(t.TempDir(), fixtureConfig())
	for _, root := range []string{"", t.TempDir()} {
		record := networkRecord{ContainerID: "retained-container", RunID: "running", Shared: true, SharedDirectory: root}
		if err := writePrivateJSON(filepath.Join(r.InstanceDir(), "network.json"), record); err != nil {
			t.Fatal(err)
		}
		if _, err := r.networkState(context.Background(), record.ContainerID); !errors.Is(err, errSharedDirectoryChanged) {
			t.Fatalf("stale transfer root was accepted: %q %v", root, err)
		}
	}
	// A current root proceeds to independent endpoint validation, rather than
	// pretending a root match proves the worker or network is healthy.
	record := networkRecord{ContainerID: "retained-container", RunID: "running", Shared: true, SharedDirectory: cage.EnvironmentDir(r.profile)}
	if err := writePrivateJSON(filepath.Join(r.InstanceDir(), "network.json"), record); err != nil {
		t.Fatal(err)
	}
	if _, err := r.networkState(context.Background(), record.ContainerID); err == nil || errors.Is(err, errSharedDirectoryChanged) {
		t.Fatalf("current transfer root skipped endpoint validation: %v", err)
	}
}
