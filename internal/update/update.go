// Package update replaces the running kelper binary in place with a release
// published on GitHub. It relies on GitHub's HTTPS for integrity (no checksum or
// signature) and supports Linux and macOS; on Windows it prints a notice because
// a running .exe cannot be overwritten.
package update

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// defaultAPIBase is the GitHub REST base for the kelper repository.
const defaultAPIBase = "https://api.github.com/repos/jthunderbird/kelper"

// userAgent is sent on every request; GitHub rejects requests without one. It is
// generic on purpose and carries no personal data.
const userAgent = "kelper-update"

// Asset is one file attached to a release.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

// Release is the subset of the GitHub release payload kelper needs.
type Release struct {
	Tag    string  `json:"tag_name"`
	Assets []Asset `json:"assets"`
}

// Options configure Run. The unexported fields are injected by tests.
type Options struct {
	// Version pins a release tag (e.g. "v1.0.42"); empty means the latest.
	Version string
	// Check reports current versus available and stops before any download.
	Check bool
	// Yes skips the confirmation prompt.
	Yes bool

	apiBase    string
	httpClient *http.Client
	goos       string
	goarch     string
	execPath   string
}

func (o Options) base() string {
	if o.apiBase != "" {
		return o.apiBase
	}
	return defaultAPIBase
}

func (o Options) client() *http.Client {
	if o.httpClient != nil {
		return o.httpClient
	}
	return &http.Client{Timeout: 30 * time.Minute}
}

func (o Options) os() string {
	if o.goos != "" {
		return o.goos
	}
	return runtime.GOOS
}

func (o Options) arch() string {
	if o.goarch != "" {
		return o.goarch
	}
	return runtime.GOARCH
}

// Run performs an update (or a --check). current is the running binary's version
// stamp. Status and the prompt go to stderr; the prompt answer is read from stdin.
func Run(ctx context.Context, current string, opts Options, stdin io.Reader, stderr io.Writer) error {
	if opts.os() == "windows" {
		fmt.Fprintln(stderr, "kelper update cannot replace a running .exe on Windows.")
		fmt.Fprintln(stderr, "Download the latest kelper-windows-amd64.exe from:")
		fmt.Fprintln(stderr, "  https://github.com/jthunderbird/kelper/releases/latest")
		return nil
	}

	target, err := resolveTarget(opts.execPath)
	if err != nil {
		return err
	}

	rel, err := fetchRelease(ctx, opts.client(), opts.base(), opts.Version)
	if err != nil {
		return err
	}

	fmt.Fprintf(stderr, "current version: %s\n", current)
	fmt.Fprintf(stderr, "release version: %s\n", rel.Tag)

	if current == rel.Tag {
		fmt.Fprintf(stderr, "already on %s; nothing to do.\n", rel.Tag)
		return nil
	}

	if opts.Check {
		fmt.Fprintf(stderr, "an update is available: %s -> %s\n", current, rel.Tag)
		return nil
	}

	asset, err := assetFor(rel, opts.os(), opts.arch())
	if err != nil {
		return err
	}

	if !opts.Yes {
		ok, err := confirm(stdin, stderr, current, rel.Tag, target, asset.Size)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(stderr, "Cancelled.")
			return nil
		}
	}

	fmt.Fprintf(stderr, "downloading %s (%s)...\n", asset.Name, humanBytes(asset.Size))
	if err := download(ctx, opts.client(), asset, target, stderr); err != nil {
		return err
	}

	fmt.Fprintf(stderr, "updated kelper to %s at %s\n", rel.Tag, target)
	return nil
}

// resolveTarget returns the real path of the binary to replace, following
// symlinks so a symlinked install updates the real file.
func resolveTarget(override string) (string, error) {
	p := override
	if p == "" {
		var err error
		p, err = os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate running binary: %w", err)
		}
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("resolve binary path %q: %w", p, err)
	}
	return resolved, nil
}

// fetchRelease retrieves the latest release, or the release for tag when non-empty.
func fetchRelease(ctx context.Context, hc *http.Client, base, tag string) (Release, error) {
	url := base + "/releases/latest"
	if tag != "" {
		url = base + "/releases/tags/" + tag
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := hc.Do(req)
	if err != nil {
		return Release{}, fmt.Errorf("query GitHub releases: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && tag != "" {
		return Release{}, fmt.Errorf("release %q not found", tag)
	}
	if resp.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("GitHub releases returned %s", resp.Status)
	}
	var rel Release
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return Release{}, fmt.Errorf("decode release: %w", err)
	}
	if rel.Tag == "" {
		return Release{}, fmt.Errorf("release has no tag")
	}
	return rel, nil
}

// assetFor returns the release asset for the given OS/arch, matching the names
// the release workflow publishes (e.g. kelper-linux-amd64, kelper-darwin-arm64).
func assetFor(rel Release, goos, goarch string) (Asset, error) {
	want := fmt.Sprintf("kelper-%s-%s", goos, goarch)
	for _, a := range rel.Assets {
		if a.Name == want {
			return a, nil
		}
	}
	return Asset{}, fmt.Errorf("release %s has no asset %q", rel.Tag, want)
}

// confirm explains what will change and asks to proceed.
func confirm(stdin io.Reader, stderr io.Writer, current, tag, target string, size int64) (bool, error) {
	fmt.Fprintf(stderr, "kelper update will:\n")
	fmt.Fprintf(stderr, "  - download kelper %s (%s)\n", tag, humanBytes(size))
	fmt.Fprintf(stderr, "  - replace the running binary at %s (currently %s)\n", target, current)
	fmt.Fprint(stderr, "Continue? [y/N]: ")
	answer, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		return false, err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

// download streams the asset to a temp file in the target's directory, then
// atomically renames it over the running binary. The original is never touched
// until the complete new file is in place.
func download(ctx context.Context, hc *http.Client, asset Asset, target string, stderr io.Writer) error {
	dir := filepath.Dir(target)
	tmp, err := tempPath(dir)
	if err != nil {
		return err
	}
	// Remove the temp file on any failure; a no-op once the rename succeeds.
	renamed := false
	defer func() {
		if !renamed {
			os.Remove(tmp)
		}
	}()

	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o755)
	if err != nil {
		if os.IsPermission(err) {
			return permissionError(dir, err)
		}
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		f.Close()
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := hc.Do(req)
	if err != nil {
		f.Close()
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		f.Close()
		return fmt.Errorf("download returned %s", resp.Status)
	}

	pw := &progressWriter{w: f, total: asset.Size, out: stderr}
	if _, err := io.Copy(pw, resp.Body); err != nil {
		f.Close()
		return fmt.Errorf("write download: %w", err)
	}
	pw.done()
	if err := f.Close(); err != nil {
		return fmt.Errorf("close download: %w", err)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return fmt.Errorf("set mode: %w", err)
	}

	if err := os.Rename(tmp, target); err != nil {
		if os.IsPermission(err) {
			return permissionError(dir, err)
		}
		return fmt.Errorf("replace %s: %w", target, err)
	}
	renamed = true
	return nil
}

// tempPath builds a unique temp path in dir (same filesystem as the target, so
// the later rename is atomic).
func tempPath(dir string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	name := fmt.Sprintf(".kelper-update-%d-%s", os.Getpid(), hex.EncodeToString(b[:]))
	return filepath.Join(dir, name), nil
}

func permissionError(dir string, err error) error {
	return fmt.Errorf("no permission to write %s (%w); re-run with sudo", dir, err)
}

// progressWriter prints a throttled one-line download progress to stderr.
type progressWriter struct {
	w        io.Writer
	out      io.Writer
	total    int64
	n        int64
	lastShow time.Time
	shown    bool
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.n += int64(n)
	now := time.Now()
	if now.Sub(p.lastShow) >= 200*time.Millisecond {
		p.lastShow = now
		p.show()
	}
	return n, err
}

func (p *progressWriter) show() {
	p.shown = true
	if p.total > 0 {
		pct := float64(p.n) / float64(p.total) * 100
		fmt.Fprintf(p.out, "\r  %s / %s (%.0f%%)", humanBytes(p.n), humanBytes(p.total), pct)
		return
	}
	fmt.Fprintf(p.out, "\r  %s", humanBytes(p.n))
}

func (p *progressWriter) done() {
	if !p.shown {
		return
	}
	p.show()
	fmt.Fprintln(p.out)
}

// humanBytes formats a byte count in binary units.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
