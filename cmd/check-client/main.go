// Command check-client verifies both the dependency graph and the actual
// binaries shipped in the lightweight desktop and its Linux deployment kit.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"runtime/debug"
	"slices"
	"strings"
)

const module = "github.com/Lee-xeo/Claude-Cage"

func main() {
	arch := flag.String("arch", "", "Linux deployment kit architecture (omit for the desktop executable)")
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	if err := verify(flag.Arg(0), *arch); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func verify(input, arch string) error {
	var info *buildinfo.BuildInfo
	var err error
	if arch == "" {
		info, err = buildinfo.ReadFile(input)
	} else {
		info, err = serverInfo(input)
	}
	if err != nil {
		return err
	}
	if err := checkBuild(info, arch); err != nil {
		return err
	}
	return checkPackages(buildSetting(info, "GOOS"), buildSetting(info, "GOARCH"), arch != "")
}

func buildSetting(info *debug.BuildInfo, key string) string {
	for _, s := range info.Settings {
		if s.Key == key {
			return s.Value
		}
	}
	return ""
}

func checkBuild(info *debug.BuildInfo, arch string) error {
	if arch == "" {
		if info.Path != module+"/cmd/cage-client" {
			return fmt.Errorf("unexpected client binary: %q", info.Path)
		}
	} else if info.Path != module+"/cmd/cage" || buildSetting(info, "GOOS") != "linux" || buildSetting(info, "GOARCH") != arch || buildSetting(info, "CGO_ENABLED") != "0" || !slices.Contains(strings.Split(buildSetting(info, "-tags"), ","), "cage_cloud") {
		return fmt.Errorf("expected a container-only linux/%s server built with CGO_ENABLED=0 and -tags cage_cloud", arch)
	}
	for _, dep := range info.Deps {
		if err := checkPackage(dep.Path, arch != ""); err != nil {
			return err
		}
	}
	return nil
}

// Build information describes modules, not packages within the main module.
// Also inspect go list so that internal/vm cannot slip through a local import.
func checkPackages(platform, arch string, cloud bool) error {
	args := []string{"list", "-deps", "-mod=readonly"}
	if cloud {
		args = append(args, "-tags", "cage_cloud", "./cmd/cage")
	} else {
		args = append(args, "./cmd/cage-client")
	}
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), "GOOS="+platform, "GOARCH="+arch, "CGO_ENABLED=0")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("list build dependencies: %w", err)
	}
	for _, name := range strings.Fields(string(out)) {
		if err := checkPackage(name, cloud); err != nil {
			return err
		}
	}
	return nil
}

func checkPackage(name string, cloud bool) error {
	forbidden := []string{
		module + "/internal/vm",
		module + "/internal/limaembed",
		"github.com/lima-vm/lima/v2",
		"github.com/Code-Hex/vz",
		"github.com/digitalocean/go-qemu",
		"github.com/lima-vm/go-qcow2reader",
	}
	// Only the server runs containerenv's userspace Ethernet and DNS stack.
	// It passes frames through a pipe and does not launch a hypervisor.
	if !cloud {
		forbidden = append(forbidden, "github.com/containers/gvisor-tap-vsock", module+"/internal/containerenv", module+"/internal/workbench")
	}

	for _, root := range forbidden {
		if name == root || strings.HasPrefix(name, root+"/") {
			return fmt.Errorf("disallowed client package: %s", name)
		}
	}
	return nil
}

// Inspect the server and any existing image helpers. Never run the server
// or unpack paths supplied by a private archive into the build directory.
func serverInfo(filename string) (*buildinfo.BuildInfo, error) {
	f, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	reader := tar.NewReader(f)
	var info *buildinfo.BuildInfo
	var online, compressed, offline bool
	var helpers [][]byte
	serverHash := sha256.New()
	for {
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := path.Clean(h.Name)
		switch name {
		case "engine-downloads":
			online = true
		case "guest.tar.zst":
			if offline || h.Typeflag != tar.TypeReg {
				return nil, errors.New("expected one regular cloud image")
			}
			offline = true
			helpers, err = imageRuntimes(reader)
			if err != nil {
				return nil, fmt.Errorf("inspect guest image: %w", err)
			}
		case "cage", "cage.gz":
			if info != nil || h.Typeflag != tar.TypeReg {
				return nil, errors.New("expected one regular cloud server executable")
			}
			compressed = name == "cage.gz"
			info, err = readServer(reader, compressed, serverHash)
			if err != nil {
				return nil, err
			}
		}
	}
	if info == nil || online != compressed || offline == online {
		return nil, errors.New("cloud kit has no matching server binary")
	}
	for _, hash := range helpers {
		if !bytes.Equal(hash, serverHash.Sum(nil)) {
			return nil, errors.New("offline image contains a different runtime executable; rebuild the image with the container-only server")
		}
	}
	return info, nil
}

func readServer(r io.Reader, compressed bool, hash io.Writer) (*buildinfo.BuildInfo, error) {
	if compressed {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	}
	f, err := os.CreateTemp("", "check-cloud-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = io.Copy(io.MultiWriter(f, hash), r); err != nil {
		return nil, err
	}
	return buildinfo.Read(f)
}
