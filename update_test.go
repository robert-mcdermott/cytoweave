package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewerVersion(t *testing.T) {
	tests := []struct {
		current string
		latest  string
		want    bool
	}{
		{"0.8.1", "v0.8.2", true},
		{"0.8.9", "v0.8.10", true},
		{"0.9.9", "v1.0.0", true},
		{"0.8.1", "v0.8.1", false},
		{"0.9.0", "v0.8.9", false},
		{"0.8.1", "v0.8.2-beta", false},
		{"0.8.1", "v0.08.2", false},
		{"0.8.1", "../../bad", false},
	}
	for _, tt := range tests {
		if got := newerVersion(tt.current, tt.latest); got != tt.want {
			t.Errorf("newerVersion(%q, %q) = %v, want %v", tt.current, tt.latest, got, tt.want)
		}
	}
}

func TestReleaseUpdateRequiresAssets(t *testing.T) {
	var r githubRelease
	if err := json.Unmarshal([]byte("{\"tag_name\":\"v0.8.2\",\"assets\":[{\"name\":\"cytoweave-windows-amd64.exe\"},{\"name\":\"SHA256SUMS\"}]}"), &r); err != nil {
		t.Fatal(err)
	}
	got := releaseUpdate(r, "0.8.1", "cytoweave-windows-amd64.exe")
	if !got.Available || !got.CanInstall || got.Latest != "0.8.2" || got.URL != updateReleases+"/tag/v0.8.2" {
		t.Fatalf("unexpected result: %+v", got)
	}
	got = releaseUpdate(r, "0.8.1", "cytoweave-linux-amd64")
	if !got.Available || got.CanInstall {
		t.Fatalf("unsupported asset: %+v", got)
	}
	r.Prerelease = true
	if releaseUpdate(r, "0.8.1", "cytoweave-windows-amd64.exe").Available {
		t.Fatal("prerelease offered as a stable update")
	}
}

func TestExpectedUpdateHash(t *testing.T) {
	sum := sha256.Sum256([]byte("binary"))
	hash := hex.EncodeToString(sum[:])
	line := hash + "  cytoweave.exe\n"
	got, err := expectedUpdateHash(line, "cytoweave.exe")
	if err != nil || hex.EncodeToString(got) != hash {
		t.Fatalf("got %x, %v", got, err)
	}
	for _, manifest := range []string{"", line + line, strings.Repeat("x", 64) + "  cytoweave.exe\n"} {
		if _, err := expectedUpdateHash(manifest, "cytoweave.exe"); err == nil {
			t.Fatal("invalid checksum accepted")
		}
	}
}

func TestUpdateEndpointRequiresLocalConfirmation(t *testing.T) {
	u := newUpdater(config{})
	mux := http.NewServeMux()
	u.register(mux)
	for _, test := range []struct {
		peer   string
		host   string
		header string
	}{
		{"192.0.2.1:1234", "localhost:8770", "confirmed"},
		{"127.0.0.1:1234", "evil.example:8770", "confirmed"},
		{"127.0.0.1:1234", "localhost:8770", ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://"+test.host+"/api/update", strings.NewReader("{}"))
		req.RemoteAddr = test.peer
		req.Header.Set("X-CytoWeave-Update", test.header)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("unexpected status for %+v: %d", test, w.Code)
		}
	}
}
