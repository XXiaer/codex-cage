package main

import (
	"runtime"
	"runtime/debug"
	"testing"
)

func TestClientExcludesWorkloadRuntime(t *testing.T) {
	t.Chdir("../..")
	for _, arch := range []string{"", "amd64", "arm64"} {
		name, platform, cpu := "client", runtime.GOOS, runtime.GOARCH
		if arch != "" {
			name, platform, cpu = "cloud-"+arch, "linux", arch
		}
		t.Run(name, func(t *testing.T) {
			if err := checkPackages(platform, cpu, arch != ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRejectFullServerInClientKit(t *testing.T) {
	info := &debug.BuildInfo{Path: module + "/cmd/cage", Settings: []debug.BuildSetting{{Key: "GOOS", Value: "linux"}, {Key: "GOARCH", Value: "arm64"}, {Key: "CGO_ENABLED", Value: "0"}}}
	if err := checkBuild(info, "arm64"); err == nil {
		t.Fatal("accepted server built without cage_cloud")
	}
	info.Settings = append(info.Settings, debug.BuildSetting{Key: "-tags", Value: "cage_cloud"})
	if err := checkBuild(info, "amd64"); err == nil {
		t.Fatal("accepted server for another CPU")
	}
	if err := checkBuild(info, "arm64"); err != nil {
		t.Fatal(err)
	}
	info.Deps = []*debug.Module{{Path: "github.com/lima-vm/lima/v2"}}
	if err := checkBuild(info, "arm64"); err == nil {
		t.Fatal("accepted Lima dependency")
	}
}
