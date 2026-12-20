package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

type tarEntry struct {
	name string
	data []byte
}

func archive(t *testing.T, files ...tarEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, file := range files {
		if err := w.WriteHeader(&tar.Header{Name: file.name, Size: int64(len(file.data)), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(file.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestInspectOfflineKitImage(t *testing.T) {
	// Any Go executable suffices here. Its build settings are checked separately.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	server, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	manifest := tarEntry{"manifest.json", []byte(`[{"Layers":["blobs/sha256/base","image/layer.tar"]}]`)}
	base := tarEntry{"blobs/sha256/base", archive(t, tarEntry{"bin/tool", []byte("ok")})}
	for _, tc := range []struct {
		name   string
		inner  tarEntry
		wantOK bool
	}{
		{"no bundled helper", tarEntry{"etc/os-release", []byte("debian")}, true},
		{"same helper", tarEntry{"usr/local/lib/cage-runtime", server}, true},
		{"stale helper", tarEntry{"./usr/local/lib/cage-runtime", []byte("old full server")}, false},
		{"stale active helper", tarEntry{"usr/local/lib/container-runtime", []byte("old full server")}, false},
		{"missing layer", tarEntry{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := []tarEntry{base}
			if tc.inner.name != "" {
				var layer bytes.Buffer
				gz := gzip.NewWriter(&layer)
				if _, err := gz.Write(archive(t, tc.inner)); err != nil {
					t.Fatal(err)
				}
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
				entries = append(entries, tarEntry{"image/layer.tar", layer.Bytes()})
			}
			// Both manifests and the outer executable can appear last.
			image := archive(t, append(entries, manifest)...)
			kit := archive(t, tarEntry{"guest.tar.zst", z.EncodeAll(image, nil)}, tarEntry{"cage", server})
			name := filepath.Join(t.TempDir(), "kit.tar")
			if err := os.WriteFile(name, kit, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := serverInfo(name); (err == nil) != tc.wantOK {
				t.Fatalf("valid=%t, got %v", tc.wantOK, err)
			}
		})
	}
}
