package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

// IO is where a command reads and writes.
type IO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Stdio is the process's own.
func Stdio() IO {
	return IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
}

var versionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*(-[A-Za-z0-9.]+)?$`)

// Command names this program in the messages of the commands it shares with
// other entry points. A program that embeds this package, such as Cage, sets
// its own before calling Main.
var Command = "agent-vm"

// UpdateHint, when set, replaces the installer-based suggestion of
// `version --min`: a program that embeds this package knows how it updates.
var UpdateHint string

// StaleBaseHint, when set, replaces the advice to re-clone a VM whose base
// was rebuilt. A program whose VM disk holds the user's data, such as Cage,
// names its own repair path instead of --reset, which deletes that disk.
var StaleBaseHint string

// BuildInfo handles only metadata commands, with no runtime or profile.
func BuildInfo(command string, args []string, io IO) int {
	switch command {
	case "version", "--version", "-V":
		return versionCmd(args, io)
	case "licenses":
		return licensesCmd(args, io)
	default:
		return 2
	}
}

// `version [--min X.Y.Z]`: silent and 0 when this agent-vm is at least
// X.Y.Z, an error and 1 when older, 2 when the call itself is wrong.
func versionCmd(args []string, io IO) int {
	if len(args) == 0 {
		fmt.Fprintln(io.Stdout, version.Version)
		return 0
	}
	want := ""
	for len(args) > 0 {
		switch a := args[0]; {
		case a == "--min":
			if len(args) < 2 {
				fmt.Fprintln(io.Stderr, "Error: --min needs a version (e.g. --min 0.2.0)")
				return 2
			}
			want, args = args[1], args[2:]
		case strings.HasPrefix(a, "--min="):
			want, args = strings.TrimPrefix(a, "--min="), args[1:]
		default:
			fmt.Fprintf(io.Stderr, "Error: unknown option for version: %s\n", a)
			return 2
		}
	}
	if !versionRe.MatchString(want) {
		fmt.Fprintf(io.Stderr, "Error: --min expects a version like 1.2.3 (got: '%s')\n", want)
		return 2
	}
	if version.AtLeast(version.Version, want) {
		return 0
	}
	fmt.Fprintf(io.Stderr, "Error: %s %s is older than the required %s.\n", Command, version.Version, want)
	fmt.Fprintf(io.Stderr, "  Update it:  %s\n", updateCommand())
	return 1
}

// updateCommand is how this copy of agent-vm is updated: by what installed
// it. The installer's copy would otherwise land in ~/.local/bin, ahead of a
// package's on the PATH, and hide its updates.
func updateCommand() string {
	if UpdateHint != "" {
		return UpdateHint
	}
	exe, err := self()
	if err != nil {
		exe = ""
	}
	return updateCommandFor(exe)
}

func updateCommandFor(exe string) string {
	switch {
	case strings.HasPrefix(exe, "/nix/store/"):
		return "with Nix, as installed (nix profile upgrade agent-vm, or the flake input)"
	case strings.Contains(exe, "/Cellar/agent-vm/"):
		return "brew upgrade agent-vm"
	case exe == "/usr/bin/agent-vm":
		return "install the .deb or .rpm of https://github.com/sylvinus/agent-vm/releases/latest"
	}
	return "curl -fsSL https://www.agent-vm.org/install.sh | sh"
}

// self is this executable, links resolved.
func self() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}
