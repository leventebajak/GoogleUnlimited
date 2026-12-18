package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func archiveFor(t *testing.T, content []byte) []byte {
	var buf bytes.Buffer
	name := BinaryName(runtime.GOOS)
	if runtime.GOOS == "windows" {
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("googleunlimited/" + name)
		w.Write(content)
		zw.Close()
		return buf.Bytes()
	}
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "googleunlimited/" + name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg})
	tw.Write(content)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// fakeGitHub serves a release whose SHA256SUMS line can be corrupted.
func fakeGitHub(t *testing.T, archive []byte, badSum bool) {
	asset := AssetName(runtime.GOOS, runtime.GOARCH)
	sum := sha256.Sum256(archive)
	hexSum := hex.EncodeToString(sum[:])
	if badSum {
		hexSum = strings.Repeat("0", 64)
	}
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"v9.9.9","assets":[{"name":%q,"browser_download_url":%q},{"name":"SHA256SUMS","browser_download_url":%q}]}`,
				asset, srv.URL+"/dl/"+asset, srv.URL+"/dl/SHA256SUMS")
		case "/dl/" + asset:
			w.Write(archive)
		case "/dl/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n%s  other_file.zip\n", hexSum, asset, strings.Repeat("1", 64))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	oldBase, oldHosts, oldClient := APIBase, allowedHosts, httpClient
	APIBase = srv.URL
	allowedHosts = []string{u.Hostname()}
	c := srv.Client()
	c.CheckRedirect = checkRedirect
	httpClient = c
	t.Cleanup(func() { APIBase, allowedHosts, httpClient = oldBase, oldHosts, oldClient })
}

func TestUpdateInstallsVerifiedBinary(t *testing.T) {
	newBin := []byte("NEW BINARY")
	fakeGitHub(t, archiveFor(t, newBin), false)
	r, err := Check(context.Background(), "owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if r.Tag != "v9.9.9" || !Newer("v1.0.0", r.Tag) || Newer("9.9.9", r.Tag) {
		t.Fatalf("release %+v", r)
	}
	bin, err := Download(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), BinaryName(runtime.GOOS))
	os.WriteFile(exe, []byte("OLD"), 0o755)
	if err := Install(exe, bin); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); string(got) != string(newBin) {
		t.Fatalf("installed %q", got)
	}
	CleanupOld(exe)
	if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
		t.Fatal(".old left behind")
	}
}

func TestUpdateRefusesBadChecksum(t *testing.T) {
	fakeGitHub(t, archiveFor(t, []byte("EVIL")), true)
	r, err := Check(context.Background(), "owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Download(context.Background(), r); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefusesOtherHosts(t *testing.T) {
	if _, err := get(context.Background(), "https://example.com/x", 10); err == nil {
		t.Fatal("downloaded from a host that is not GitHub")
	}
	if _, err := get(context.Background(), "http://github.com/x", 10); err == nil {
		t.Fatal("plain http allowed")
	}
	for _, bad := range []string{"owner", "../x", "a/b/c", "a/b c"} {
		if validRepo(bad) {
			t.Errorf("repo %q accepted", bad)
		}
	}
}
