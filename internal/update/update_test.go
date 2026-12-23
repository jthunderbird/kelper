package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssetFor(t *testing.T) {
	rel := Release{
		Tag: "v1.0.42",
		Assets: []Asset{
			{Name: "kelper-linux-amd64", URL: "u1", Size: 10},
			{Name: "kelper-darwin-arm64", URL: "u2", Size: 20},
			{Name: "kelper-windows-amd64.exe", URL: "u3", Size: 30},
		},
	}
	tests := []struct {
		goos, goarch, wantURL string
		wantErr               bool
	}{
		{"linux", "amd64", "u1", false},
		{"darwin", "arm64", "u2", false},
		{"linux", "arm64", "", true},
	}
	for _, tt := range tests {
		got, err := assetFor(rel, tt.goos, tt.goarch)
		if tt.wantErr {
			if err == nil {
				t.Errorf("%s/%s: want error, got none", tt.goos, tt.goarch)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s/%s: unexpected error: %v", tt.goos, tt.goarch, err)
			continue
		}
		if got.URL != tt.wantURL {
			t.Errorf("%s/%s: got %q, want %q", tt.goos, tt.goarch, got.URL, tt.wantURL)
		}
	}
}

func TestFetchReleaseLatest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases/latest" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if ua := r.Header.Get("User-Agent"); ua == "" {
			t.Error("missing User-Agent header")
		}
		w.Write([]byte(`{"tag_name":"v1.0.9","assets":[{"name":"kelper-linux-amd64","browser_download_url":"http://x/a","size":5}]}`))
	}))
	defer srv.Close()

	rel, err := fetchRelease(context.Background(), srv.Client(), srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Tag != "v1.0.9" {
		t.Errorf("tag = %q, want v1.0.9", rel.Tag)
	}
	if len(rel.Assets) != 1 || rel.Assets[0].Size != 5 {
		t.Errorf("assets = %+v", rel.Assets)
	}
}

func TestFetchReleaseTagNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases/tags/v9.9.9" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := fetchRelease(context.Background(), srv.Client(), srv.URL, "v9.9.9")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("want not-found error, got %v", err)
	}
}

func TestConfirm(t *testing.T) {
	for _, tt := range []struct {
		answer string
		want   bool
	}{
		{"y\n", true},
		{"yes\n", true},
		{"Y\n", true},
		{"n\n", false},
		{"\n", false},
		{"", false},
	} {
		var out strings.Builder
		got, err := confirm(strings.NewReader(tt.answer), &out, "dev", "v1.0.1", "/usr/local/bin/kelper", 100)
		if err != nil {
			t.Fatalf("answer %q: %v", tt.answer, err)
		}
		if got != tt.want {
			t.Errorf("answer %q: got %v, want %v", tt.answer, got, tt.want)
		}
	}
}

func TestDownloadWritesAndSwaps(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "kelper")
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("NEWBINARY"))
	}))
	defer srv.Close()

	asset := Asset{Name: "kelper-linux-amd64", URL: srv.URL, Size: int64(len("NEWBINARY"))}
	var out strings.Builder
	if err := download(context.Background(), srv.Client(), asset, target, &out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "NEWBINARY" {
		t.Errorf("target = %q, want NEWBINARY", got)
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".kelper-update-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestDownloadFailureLeavesOriginal(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "kelper")
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	asset := Asset{Name: "kelper-linux-amd64", URL: srv.URL, Size: 9}
	var out strings.Builder
	err := download(context.Background(), srv.Client(), asset, target, &out)
	if err == nil {
		t.Fatal("want error on failed download")
	}
	got, _ := os.ReadFile(target)
	if string(got) != "OLD" {
		t.Errorf("target changed on failure: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".kelper-update-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestRunCheckNoWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "kelper")
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v1.0.9","assets":[{"name":"kelper-linux-amd64","browser_download_url":"http://x","size":5}]}`))
	}))
	defer srv.Close()

	var out strings.Builder
	opts := Options{Check: true, apiBase: srv.URL, httpClient: srv.Client(), goos: "linux", goarch: "amd64", execPath: target}
	if err := Run(context.Background(), "v1.0.1", opts, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(target); string(got) != "OLD" {
		t.Errorf("--check wrote to target: %q", got)
	}
	if !strings.Contains(out.String(), "v1.0.9") {
		t.Errorf("--check output missing release version: %q", out.String())
	}
}

func TestRunWindowsNotice(t *testing.T) {
	var out strings.Builder
	opts := Options{goos: "windows", goarch: "amd64"}
	if err := Run(context.Background(), "v1.0.1", opts, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "releases/latest") {
		t.Errorf("windows notice missing releases link: %q", out.String())
	}
}

func TestRunAlreadyCurrent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "kelper")
	os.WriteFile(target, []byte("OLD"), 0o755)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v1.0.9","assets":[]}`))
	}))
	defer srv.Close()

	var out strings.Builder
	opts := Options{apiBase: srv.URL, httpClient: srv.Client(), goos: "linux", goarch: "amd64", execPath: target}
	if err := Run(context.Background(), "v1.0.9", opts, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already on v1.0.9") {
		t.Errorf("output: %q", out.String())
	}
}

func TestHumanBytes(t *testing.T) {
	for _, tt := range []struct {
		n    int64
		want string
	}{
		{512, "512 B"},
		{1024, "1.0 KiB"},
		{1536, "1.5 KiB"},
		{1048576, "1.0 MiB"},
	} {
		if got := humanBytes(tt.n); got != tt.want {
			t.Errorf("humanBytes(%d) = %q, want %q", tt.n, got, tt.want)
		}
	}
}
