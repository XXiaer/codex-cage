package appupdate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate"
	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/managed"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

func TestUpdateCheckWaitsForProxyButDownloadReportsFailure(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		http.Error(w, "unexpected network request", http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	for _, operation := range []string{"check", "download"} {
		t.Run(operation, func(t *testing.T) {
			profile := t.TempDir()
			config := filepath.Join(profile, "config.json")
			data, _ := json.Marshal(cage.DefaultConfig())
			if err := os.WriteFile(config, data, 0600); err != nil {
				t.Fatal(err)
			}
			state, err := managed.Updater().Check(context.Background(), config)
			if err != nil || state.Phase != "current" {
				t.Fatalf("expected disabled Check: err=%v %+v", err, state)
			}
			var output bytes.Buffer
			code := managed.Updater().Run(config, []string{operation}, &output)
			state = appupdate.State{}
			decoder := json.NewDecoder(&output)
			count := 0
			for {
				var next appupdate.State
				err := decoder.Decode(&next)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				state = next
				count++
			}
			if code != 0 || count != 1 || state.Phase != "current" {
				t.Fatalf("expected disabled update %s: code=%d count=%d %+v", operation, code, count, state)
			}
			info, err := diagnostics.New(profile).Info()
			if err != nil || info.Bytes != 0 {
				t.Fatalf("disabled update logged diagnostics: %+v %v", info, err)
			}
			if hits := proxyHits.Load(); hits != 0 {
				t.Fatalf("expected no network requests, got %d proxy hits", hits)
			}
		})
	}
}
