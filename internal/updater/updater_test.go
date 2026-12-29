package updater

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/blang/semver"
)

// fakeRelease serves the GitHub Releases API for one release of nbdns.
type fakeRelease struct {
	tag      string
	archive  []byte
	checksum []byte // nil publishes no .sha256 asset
}

func releaseArchive(t *testing.T, binary string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	name := "nbdns"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	header := &zip.FileHeader{Name: name, Method: zip.Deflate}
	header.SetMode(0755)
	file, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(binary)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func serveRelease(t *testing.T, release fakeRelease) *Updater {
	t.Helper()
	archiveName := fmt.Sprintf("nbdns_%s_%s.zip", runtime.GOOS, runtime.GOARCH)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if values := r.Header.Values("X-GitHub-Api-Version"); len(values) != 1 || values[0] != "2026-03-10" {
			t.Errorf("%s: API version = %v", r.URL.Path, values)
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected credentials on local endpoint")
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/repos/example/nbdns/releases"):
			assets := []map[string]any{{"id": 1, "name": archiveName, "browser_download_url": server.URL + "/download/" + archiveName}}
			if release.checksum != nil {
				assets = append(assets, map[string]any{"id": 2, "name": archiveName + ".sha256", "browser_download_url": server.URL + "/download/" + archiveName + ".sha256"})
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"tag_name": release.tag, "name": release.tag, "assets": assets}})
		case strings.HasSuffix(r.URL.Path, "/releases/assets/1"):
			if r.Header.Get("Accept") != "application/octet-stream" {
				t.Errorf("unexpected asset media type %q", r.Header.Get("Accept"))
			}
			_, _ = w.Write(release.archive)
		case strings.HasSuffix(r.URL.Path, "/releases/assets/2"):
			_, _ = w.Write(release.checksum)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	updater, err := New("example/nbdns", server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	return updater
}

func installedBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nbdns")
	if err := os.WriteFile(path, []byte("old binary"), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestApplyInstallsVerifiedRelease(t *testing.T) {
	archive := releaseArchive(t, "new binary")
	for name, checksum := range map[string]string{
		"digest only":      digest(archive),
		"sha256sum format": digest(archive) + "  nbdns_linux_arm64.zip\n",
		"upper case":       strings.ToUpper(digest(archive)) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			updater := serveRelease(t, fakeRelease{tag: "v2.0.0", archive: archive, checksum: []byte(checksum)})
			if latest, found, err := updater.Latest(); err != nil || !found || latest.String() != "2.0.0" {
				t.Fatalf("Latest = %v, %v, %v", latest, found, err)
			}
			path := installedBinary(t)
			installed, updated, err := updater.Apply(semver.MustParse("1.9.0"), path)
			if err != nil || !updated || installed.String() != "2.0.0" {
				t.Fatalf("Apply = %v, %v, %v", installed, updated, err)
			}
			if content, _ := os.ReadFile(path); string(content) != "new binary" {
				t.Errorf("installed binary = %q", content)
			}
		})
	}
}

// A release whose archive does not match its checksum, or that has no usable
// checksum, must leave the installed binary untouched.
func TestApplyRejectsUnverifiedRelease(t *testing.T) {
	archive := releaseArchive(t, "new binary")
	empty := releaseArchive(t, "")
	for name, release := range map[string]fakeRelease{
		"tampered archive":     {tag: "v2.0.0", archive: releaseArchive(t, "tampered binary"), checksum: []byte(digest(archive))},
		"missing checksum":     {tag: "v2.0.0", archive: archive},
		"empty checksum":       {tag: "v2.0.0", archive: archive, checksum: []byte{}},
		"short checksum":       {tag: "v2.0.0", archive: archive, checksum: []byte(digest(archive)[:20])},
		"not a hex digest":     {tag: "v2.0.0", archive: archive, checksum: []byte(strings.Repeat("z", 64))},
		"truncated archive":    {tag: "v2.0.0", archive: archive[:len(archive)/2], checksum: []byte(digest(archive))},
		"verified invalid ZIP": {tag: "v2.0.0", archive: archive[:10], checksum: []byte(digest(archive[:10]))},
		"empty binary":         {tag: "v2.0.0", archive: empty, checksum: []byte(digest(empty))},
	} {
		t.Run(name, func(t *testing.T) {
			updater := serveRelease(t, release)
			path := installedBinary(t)
			installed, updated, err := updater.Apply(semver.MustParse("1.9.0"), path)
			if err == nil || updated || installed.String() != "1.9.0" {
				t.Fatalf("Apply = %v, %v, %v, want an error", installed, updated, err)
			}
			if content, _ := os.ReadFile(path); string(content) != "old binary" {
				t.Errorf("binary replaced by an unverified release: %q", content)
			}
		})
	}
}

func TestApplyNeverDowngradesOrReinstalls(t *testing.T) {
	archive := releaseArchive(t, "new binary")
	updater := serveRelease(t, fakeRelease{tag: "v2.0.0", archive: archive, checksum: []byte(digest(archive))})
	for _, current := range []string{"2.0.0", "2.1.0"} {
		path := installedBinary(t)
		installed, updated, err := updater.Apply(semver.MustParse(current), path)
		if err != nil || updated || installed.String() != current {
			t.Errorf("Apply from %s = %v, %v, %v", current, installed, updated, err)
		}
		if content, _ := os.ReadFile(path); string(content) != "old binary" {
			t.Errorf("binary replaced when running %s: %q", current, content)
		}
	}
}

func TestLatestChoosesHighestStablePlatformAndRequiresMatchingChecksum(t *testing.T) {
	name := fmt.Sprintf("nbdns_%s_%s.zip", runtime.GOOS, runtime.GOARCH)
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing=%t", missing), func(t *testing.T) {
			assets := []map[string]any{{"name": name, "id": 10}, {"name": name + ".sha256", "id": 11}}
			selected := assets
			if missing {
				selected = assets[:1]
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"tag_name": "v9.1.0", "draft": true, "assets": assets},
					{"tag_name": "v9.0.0", "prerelease": true, "assets": assets},
					{"tag_name": "v8.0.0-beta.1", "assets": assets},
					{"tag_name": "v7.0.0", "assets": []map[string]any{{"id": 21, "name": "other_" + name}}},
					{"tag_name": "v2.10.0", "assets": selected},
					{"tag_name": "v2.9.0", "assets": assets},
				})
			}))
			defer server.Close()
			updater, err := New("example/nbdns", server.URL+"/")
			if err != nil {
				t.Fatal(err)
			}
			got, found, err := updater.Latest()
			if missing {
				if found || err == nil {
					t.Fatal("missing checksum silently fell back to an older release")
				}
			} else if err != nil || !found || got.String() != "2.10.0" {
				t.Fatalf("Latest = %v, %t, %v", got, found, err)
			}
		})
	}
}

func TestAssetRedirectKeepsAPICredentialsOnOriginalOrigin(t *testing.T) {
	download := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-GitHub-Api-Version") != "" {
			t.Error("download host received GitHub API headers")
		}
		fmt.Fprint(w, "data")
	}))
	defer download.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/example/nbdns/releases/assets/123" || r.Header.Get("Authorization") != "Bearer test-only" || r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
			t.Error("unexpected API request")
		}
		http.Redirect(w, r, download.URL+"/file", http.StatusFound)
	}))
	defer api.Close()
	up, err := New("example/nbdns", api.URL)
	if err != nil {
		t.Fatal(err)
	}
	up.token = "test-only"
	if data, err := up.asset(t.Context(), 123, 4); err != nil || string(data) != "data" {
		t.Fatalf("asset: %q, %v", data, err)
	}
	if _, err := up.asset(t.Context(), 123, 3); err == nil {
		t.Fatal("accepted oversized asset")
	}
}
