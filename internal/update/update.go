// Package update replaces the running binary with the latest GitHub release of
// the repository it was built from. It talks only to api.github.com and
// GitHub's release download hosts, and installs nothing whose SHA-256 does not
// match the release's SHA256SUMS file.
//
// The checksum protects against corrupted or tampered downloads from the
// download host; it is published by the same release, so it does not protect
// against a compromised GitHub account.
package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Limits on downloaded sizes.
const (
	maxArchive = 200 << 20
	maxSums    = 64 << 10
)

// These can be replaced in tests.
var (
	APIBase = "https://api.github.com"
	// allowedHosts are the only hosts the updater connects to (redirects included).
	allowedHosts = []string{"api.github.com", "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}
	httpClient   = &http.Client{Timeout: 5 * time.Minute, CheckRedirect: checkRedirect}
)

func hostAllowed(u *url.URL) bool {
	if u.Scheme != "https" {
		return false
	}
	for _, h := range allowedHosts {
		if strings.EqualFold(u.Hostname(), h) {
			return true
		}
	}
	return false
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 5 {
		return errors.New("too many redirects")
	}
	if !hostAllowed(req.URL) {
		return fmt.Errorf("refusing redirect to %s", req.URL.Host)
	}
	return nil
}

// AssetName is the release archive for this OS and architecture.
func AssetName(goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return "googleunlimited_" + goos + "_" + goarch + ext
}

// BinaryName is the executable inside the archive.
func BinaryName(goos string) string {
	if goos == "windows" {
		return "googleunlimited.exe"
	}
	return "googleunlimited"
}

// Release is what Check found.
type Release struct {
	Tag        string
	ArchiveURL string
	SumsURL    string
	Asset      string
}

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func get(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !hostAllowed(u) {
		return nil, fmt.Errorf("refusing to download from %q", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "googleunlimited-updater")
	req.Header.Set("Accept", "application/vnd.github+json, application/octet-stream")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", u.Host+u.Path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than expected", path(u))
	}
	return b, nil
}

func path(u *url.URL) string { return u.Path }

// Check asks GitHub for the latest release of repo ("owner/name").
func Check(ctx context.Context, repo string) (*Release, error) {
	if !validRepo(repo) {
		return nil, fmt.Errorf("invalid update repository %q", repo)
	}
	b, err := get(ctx, APIBase+"/repos/"+repo+"/releases/latest", 1<<20)
	if err != nil {
		if strings.HasSuffix(err.Error(), "HTTP 404") {
			return nil, fmt.Errorf("no release has been published at https://github.com/%s/releases yet", repo)
		}
		return nil, err
	}
	var gr ghRelease
	if err := json.Unmarshal(b, &gr); err != nil {
		return nil, err
	}
	r := &Release{Tag: gr.TagName, Asset: AssetName(runtime.GOOS, runtime.GOARCH)}
	for _, a := range gr.Assets {
		switch a.Name {
		case r.Asset:
			r.ArchiveURL = a.URL
		case "SHA256SUMS":
			r.SumsURL = a.URL
		}
	}
	if r.ArchiveURL == "" {
		return r, fmt.Errorf("release %s has no %s", r.Tag, r.Asset)
	}
	if r.SumsURL == "" {
		return r, fmt.Errorf("release %s has no SHA256SUMS; not installing an unverified binary", r.Tag)
	}
	return r, nil
}

func validRepo(repo string) bool {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 {
		return false
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false
		}
		for _, c := range p {
			if !(c == '-' || c == '_' || c == '.' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
				return false
			}
		}
	}
	return true
}

// Newer reports whether tag differs from the running version (releases are
// only ever moved forward, so any different tag is an update).
func Newer(current, tag string) bool {
	return strings.TrimPrefix(tag, "v") != strings.TrimPrefix(current, "v")
}

// expectedSum finds the archive's line in SHA256SUMS.
func expectedSum(sums []byte, asset string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == asset {
			if len(f[0]) == 64 {
				return strings.ToLower(f[0]), nil
			}
		}
	}
	return "", fmt.Errorf("SHA256SUMS has no entry for %s", asset)
}

// Download fetches and verifies the release archive and returns the binary in it.
func Download(ctx context.Context, r *Release) ([]byte, error) {
	sums, err := get(ctx, r.SumsURL, maxSums)
	if err != nil {
		return nil, fmt.Errorf("download SHA256SUMS: %w", err)
	}
	want, err := expectedSum(sums, r.Asset)
	if err != nil {
		return nil, err
	}
	archive, err := get(ctx, r.ArchiveURL, maxArchive)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", r.Asset, err)
	}
	got := sha256.Sum256(archive)
	if hex.EncodeToString(got[:]) != want {
		return nil, fmt.Errorf("checksum mismatch for %s: refusing to install", r.Asset)
	}
	return extract(archive, r.Asset, BinaryName(runtime.GOOS))
}

func extract(archive []byte, asset, binary string) ([]byte, error) {
	if strings.HasSuffix(asset, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if filepath.Base(f.Name) == binary && !f.FileInfo().IsDir() {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, maxArchive*4))
			}
		}
		return nil, fmt.Errorf("%s not found in %s", binary, asset)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && filepath.Base(h.Name) == binary {
			return io.ReadAll(io.LimitReader(tr, maxArchive*4))
		}
	}
	return nil, fmt.Errorf("%s not found in %s", binary, asset)
}

// Install replaces exe with bin, keeping the old one until the swap succeeded.
// On Windows the running exe is renamed to .old (deleted by CleanupOld on the
// next start); elsewhere the new file is renamed over it.
func Install(exe string, bin []byte) error {
	tmp := exe + ".new"
	if err := os.WriteFile(tmp, bin, 0o755); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Rename(tmp, exe); err != nil {
			os.Remove(tmp)
			return err
		}
		return nil
	}
	old := exe + ".old"
	os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, exe); err != nil {
		// Roll back
		if rbErr := os.Rename(old, exe); rbErr != nil {
			return fmt.Errorf("install failed (%v) and rollback failed (%v): the previous version is %s", err, rbErr, old)
		}
		os.Remove(tmp)
		return err
	}
	return nil
}

// CleanupOld removes the previous binary left by an update on Windows.
func CleanupOld(exe string) { os.Remove(exe + ".old") }
