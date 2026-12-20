//go:build !cage_cloud

package workbench

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/Lee-xeo/Claude-Cage/shared/guestidentity"
)

func workloadChildEnv() []string { return vm.ChildEnv() }
func workloadEnv() []string      { return vm.Environ() }
func checkVirGLHost() error      { return vm.CheckVirGLHost() }

// withEnvironmentLima runs fn with the Lima home and state directory that
// cmd/cage uses for this profile. With moved storage (the packaged Windows
// default CageData included) state is a directory junction: a plain
// profile/state/lima home makes Lima resolve it, and the VM looks missing.
func (s *Server) withEnvironmentLima(fn func(*vm.Lima) error) error {
	location, err := cage.GetStorageLocation(s.profile)
	if err != nil {
		return err
	}
	home, err := cage.ProfileLimaHome(s.profile, location.Custom)
	if err != nil {
		return err
	}
	state := filepath.Join(s.profile, "state")
	if location.Custom {
		state = filepath.Dir(home)
	}
	return vm.WithLimaAt(home, state, location.Custom, fn)
}

func (s *Server) hookCurrentLima(ctx context.Context, name string) (vm.IdentityInfo, error) {
	if s.deviceReset.currentLima != nil {
		return s.deviceReset.currentLima(ctx, name)
	}
	var info vm.IdentityInfo
	err := s.withEnvironmentLima(func(l *vm.Lima) error {
		var readErr error
		info, readErr = l.CurrentIdentity(ctx, name)
		return readErr
	})
	return info, err
}

func (s *Server) hookRotateLima(ctx context.Context, name string, next *guestidentity.Identity) (*guestidentity.Identity, bool, error) {
	if s.deviceReset.rotateLima != nil {
		return s.deviceReset.rotateLima(ctx, name, next)
	}
	var previous *guestidentity.Identity
	var vzReset bool
	err := s.withEnvironmentLima(func(l *vm.Lima) error {
		var rotateErr error
		previous, vzReset, rotateErr = l.RotateIdentity(ctx, name, next)
		return rotateErr
	})
	return previous, vzReset, err
}

func (s *Server) abandonedVMRunning(ctx context.Context, name string) (bool, error) {
	if s.abandonedVMState != nil {
		return s.abandonedVMState(ctx, name)
	}
	var inst *vm.Instance
	err := s.withEnvironmentLima(func(l *vm.Lima) error {
		var getErr error
		inst, getErr = l.Get(ctx, name)
		return getErr
	})
	if errors.Is(err, vm.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A Broken VM whose config is readable still has one of its processes.
	return inst.Status == vm.Running || inst.Orphaned || inst.Status == vm.Broken && inst.ConfigErr == nil, nil
}

func (s *Server) writeHostnameMetadata(ctx context.Context, instance string, profile *guestprofile.Profile, identityHostname, profileHostname string) error {
	err := s.withEnvironmentLima(func(l *vm.Lima) error {
		return l.SetGuestHostname(ctx, instance, identityHostname)
	})
	if err != nil {
		return fmt.Errorf("写入 Lima 启动元数据失败: %w", err)
	}
	next := *profile
	next.Hostname = profileHostname
	if err := guestprofile.Replace(s.profile, &next); err != nil {
		return fmt.Errorf("写入设备配置失败: %w", err)
	}
	return nil
}
