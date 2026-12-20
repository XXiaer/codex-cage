//go:build !cage_cloud

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/cli"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/limaembed"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
)

func verifyDriverAssets() error {
	return verifyVMAssets(os.MkdirTemp, func(dir string) error {
		_, err := limaembed.WriteShare(dir)
		return err
	})
}

func runVMCommand(path, state string, args, startArgs []string, cfg cage.Config, management, keepProxy bool) int {
	if limaembed.Run(args) {
		return 0
	}
	var err error
	// Every Cage operation targets this profile's one persistent environment.
	var runVMDir string
	switch args[0] {
	case "up", "login", "shell", "run", "claude", "stop", "doctor", "access", "name":
		directory := cage.EnvironmentDir(filepath.Dir(path))
		if err := os.MkdirAll(directory, 0700); err != nil {
			return fail(err)
		}
		if args[0] == "run" {
			runVMDir, err = runEnvironmentDir(directory)
			if err != nil {
				return fail(err)
			}
		} else if err := os.Chdir(directory); err != nil {
			return fail(err)
		}
	}
	if management {
		code := cli.Main(args, cli.Stdio())
		if code == 0 && args[0] == "stop" && !keepProxy {
			if err := managedproxy.Stop(filepath.Dir(path)); err != nil {
				return fail(err)
			}
		}
		return code
	}
	if err := checkWorkloadNetwork(path, state, cfg); err != nil {
		return fail(err)
	}
	if args[0] == "setup" {
		if cfg.GuestProfile == nil {
			loc, e := cage.GetStorageLocation(filepath.Dir(path))
			if e != nil {
				return fail(e)
			}
			if !loc.HasEnvironment {
				cfg.GuestProfile, e = guestprofile.Create(filepath.Dir(path), guestprofile.Options{})
				if e != nil {
					return fail(e)
				}
			}
		}
		if err = os.MkdirAll(state, 0700); err != nil {
			return fail(err)
		}
		if err = os.WriteFile(filepath.Join(state, "setup.sh"), []byte(cfg.SetupScript()), 0600); err != nil {
			return fail(err)
		}
		memory, cpus, resourceErr := cage.ConfiguredResourceLimits(path)
		if resourceErr != nil {
			return fail(resourceErr)
		}
		disk, diskErr := cage.ConfiguredDiskLimit(path)
		if diskErr != nil {
			return fail(diskErr)
		}
		args = append([]string{"setup", "--memory", fmt.Sprint(memory), "--cpus", fmt.Sprint(cpus), "--disk", fmt.Sprint(disk), "--preinstall=node,python,firefox,gh,claude,code-server"}, requireWorkbenchTools(args[1:])...)
	}
	if args[0] == "up" {
		return startEnvironment(startArgs, cli.Stdio(), cli.Main, func() error {
			return workbench.StartGuestServices(context.Background(), path, os.Stdout, os.Stderr)
		})
	}
	if args[0] == "update-tools" {
		// Same boot as vm-start. The update writes through the project share;
		// an unmounted share would land those writes on the VM's own disk.
		// The user asked to change the environment, so remounting by restart
		// is part of that update. A normal update, with the share still
		// mounted, does not restart.
		probe, err := cli.StartArgs(nil)
		if err != nil {
			return fail(err)
		}
		if result := cli.Main(probe, cli.Stdio()); result != 0 {
			return result
		}
		if err := workbench.RunMaintenanceScript(context.Background(), path, cage.ToolsUpdateScriptFor(os.Getenv(cage.InstallTLS12Env) == "1"), os.Stdout, os.Stderr); err != nil {
			return fail(err)
		}
		return 0
	}
	if args[0] == "access" {
		args = []string{"run", "bash", "-c", `d="$HOME/.config/workbench"; test -d "$d" || d="$HOME/.config/claude-cage"; printf 'Editor password: '; sed -n 's/^password: //p' "$d/code-server.yaml"; printf 'Browser password: '; cat "$d/browser-password"; printf '\n'`}
	}
	allowed := map[string]bool{"setup": true, "run": true, "shell": true, "claude": true, "stop": true, "list": true, "doctor": true, "info": true, "name": true}
	if !allowed[args[0]] {
		return fail(fmt.Errorf("unknown cage command %q; see cage help", args[0]))
	}
	if args[0] == "run" || args[0] == "shell" || args[0] == "claude" {
		warnClosedNetwork(path, os.Stderr)
	}
	return cli.MainInVMDir(args, cli.Stdio(), runVMDir)
}
