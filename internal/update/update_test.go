package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/store"
)

func binName() string {
	if runtime.GOOS == "windows" {
		return "devlets.exe"
	}
	return "devlets"
}

// archiveFor builds the archive for this OS/arch holding one binary.
func archiveFor(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if runtime.GOOS == "windows" {
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create(binName())
		w.Write([]byte(content))
		zw.Close()
	} else {
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: binName(), Mode: 0o755, Size: int64(len(content))})
		tw.Write([]byte(content))
		tw.Close()
		gz.Close()
	}
	return buf.Bytes()
}

// manifestFor is the getdevlets.com manifest for a release: version plus the
// archive's SHA-256.
func manifestFor(version string, archive []byte) string {
	name := AssetName(version, runtime.GOOS, runtime.GOARCH)
	sum := sha256.Sum256(archive)
	return fmt.Sprintf(`{"version":%q,"sha256":{%q:%q}}`, version, name, hex.EncodeToString(sum[:]))
}

// fakeRelease serves a release with the given tag. checksumOf is the archive
// bytes the checksum line is computed from (differs from archive to simulate
// tampering). The site manifest matches the archive.
func fakeRelease(t *testing.T, tag string, archive, checksumOf []byte) *httptest.Server {
	t.Helper()
	version := strings.TrimPrefix(tag, "v")
	return fakeReleaseManifest(t, tag, archive, checksumOf, http.StatusOK, manifestFor(version, archive))
}

// fakeReleaseManifest is fakeRelease with a chosen answer for the manifest.
func fakeReleaseManifest(t *testing.T, tag string, archive, checksumOf []byte, manifestStatus int, manifest string) *httptest.Server {
	t.Helper()
	name := AssetName(strings.TrimPrefix(tag, "v"), runtime.GOOS, runtime.GOARCH)
	sum := sha256.Sum256(checksumOf)
	checks := hex.EncodeToString(sum[:]) + "  " + name + "\n" +
		strings.Repeat("0", 64) + "  devlets_other.tar.gz\n"
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/joaquingalang/devlets-relay/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":%q,"assets":[{"name":%q,"browser_download_url":%q},{"name":"checksums.txt","browser_download_url":%q}]}`,
			tag, name, srv.URL+"/dl/"+name, srv.URL+"/dl/checksums.txt")
	})
	mux.HandleFunc("/relay/release.json", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(manifestStatus)
		w.Write([]byte(manifest))
	})
	mux.HandleFunc("/dl/checksums.txt", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(checks)) })
	mux.HandleFunc("/dl/"+name, func(w http.ResponseWriter, r *http.Request) { w.Write(archive) })
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func setup(t *testing.T, srv *httptest.Server, current string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), binName())
	if err := os.WriteFile(exe, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldBase, oldCur, oldExe, oldMan := BaseURL, Current, ExePath, ManifestURL
	BaseURL, Current, ExePath, ManifestURL = srv.URL, current, func() (string, error) { return exe, nil }, srv.URL+"/relay/release.json"
	t.Cleanup(func() { BaseURL, Current, ExePath, ManifestURL = oldBase, oldCur, oldExe, oldMan })
	return exe
}

func TestUpdateVerifiesChecksum(t *testing.T) {
	good := archiveFor(t, "NEW")
	bad := archiveFor(t, "TAMPERED")
	srv := fakeRelease(t, "v1.2.0", bad, good) // checksums.txt describes another archive
	exe := setup(t, srv, "1.1.0")

	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("want checksum error, got %v", err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "OLD" {
		t.Errorf("binary changed to %q despite bad checksum", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if len(entries) != 1 {
		t.Errorf("leftover files after failed update: %v", entries)
	}
}

func TestUpdateApplies(t *testing.T) {
	a := archiveFor(t, "NEW")
	srv := fakeRelease(t, "v1.10.0", a, a)
	exe := setup(t, srv, "v1.9.0")

	if err := Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "NEW" {
		t.Errorf("binary = %q, want NEW", got)
	}
	CleanupOld() // the .old left on Windows goes away on the next run
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if len(entries) != 1 {
		t.Errorf("leftover files: %v", entries)
	}
}

func TestUpdateNotNewer(t *testing.T) {
	a := archiveFor(t, "NEW")
	for _, c := range []struct {
		cur, latest string
		newer       bool
	}{
		{"1.2.0", "v1.2.0", false},
		{"v1.3.0", "v1.2.0", false},
		{"0.9.0", "v0.10.0", true},
		{"dev", "v9.0.0", false},
	} {
		srv := fakeRelease(t, c.latest, a, a)
		exe := setup(t, srv, c.cur)
		latest, newer, err := Check(context.Background())
		if err != nil || newer != c.newer || latest != strings.TrimPrefix(c.latest, "v") {
			t.Errorf("Check(%s vs %s) = %q,%v,%v", c.cur, c.latest, latest, newer, err)
		}
		if !c.newer && c.cur != "dev" {
			if err := Apply(context.Background()); err != nil {
				t.Errorf("Apply when not newer: %v", err)
			}
			if got, _ := os.ReadFile(exe); string(got) != "OLD" {
				t.Errorf("%s vs %s: binary replaced although not newer", c.cur, c.latest)
			}
		}
	}
}

func TestAssetNames(t *testing.T) {
	for _, c := range []struct{ os, arch, want string }{
		{"windows", "amd64", "devlets_1.0.0_windows_amd64.zip"},
		{"windows", "arm64", "devlets_1.0.0_windows_arm64.zip"},
		{"darwin", "arm64", "devlets_1.0.0_darwin_all.tar.gz"},
		{"darwin", "amd64", "devlets_1.0.0_darwin_all.tar.gz"},
		{"linux", "amd64", "devlets_1.0.0_linux_amd64.tar.gz"},
		{"linux", "arm64", "devlets_1.0.0_linux_arm64.tar.gz"},
	} {
		if got := AssetName("1.0.0", c.os, c.arch); got != c.want {
			t.Errorf("AssetName(%s,%s) = %s, want %s", c.os, c.arch, got, c.want)
		}
	}
}

func TestNoticeOncePerWeek(t *testing.T) {
	t.Setenv("DEVLETS_CONFIG_DIR", t.TempDir())
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		fmt.Fprint(w, `{"tag_name":"v2.0.0","assets":[]}`)
	}))
	defer srv.Close()
	setup(t, srv, "1.0.0")
	now := time.Now()

	var out bytes.Buffer
	Notice(&out, now)
	if !strings.Contains(out.String(), "A newer version is available: devlets update") {
		t.Fatalf("no notice: %q", out.String())
	}
	out.Reset()
	Notice(&out, now.Add(24*time.Hour))
	if out.Len() != 0 || hits != 1 {
		t.Errorf("checked again within a week: out=%q hits=%d", out.String(), hits)
	}
	Notice(&out, now.Add(8*24*time.Hour))
	if hits != 2 || out.Len() == 0 {
		t.Errorf("no re-check after a week: hits=%d", hits)
	}
}

func TestNoticeSilentOnError(t *testing.T) {
	t.Setenv("DEVLETS_CONFIG_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", 500)
	}))
	defer srv.Close()
	setup(t, srv, "1.0.0")
	var out bytes.Buffer
	Notice(&out, time.Now())
	if out.Len() != 0 {
		t.Errorf("printed on error: %q", out.String())
	}
	_ = store.Dir
}

func TestUpdateRefusesForeignAssetHost(t *testing.T) {
	var evil int
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { evil++ }))
	defer evilSrv.Close()
	name := AssetName("2.0.0", runtime.GOOS, runtime.GOARCH)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/relay/release.json" {
			fmt.Fprint(w, manifestFor("2.0.0", nil))
			return
		}
		fmt.Fprintf(w, `{"tag_name":"v2.0.0","assets":[{"name":%q,"browser_download_url":%q},{"name":"checksums.txt","browser_download_url":%q}]}`,
			name, evilSrv.URL+"/a", evilSrv.URL+"/c")
	}))
	defer api.Close()
	exe := setup(t, api, "1.0.0")
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("want refusal, got %v", err)
	}
	if evil != 0 {
		t.Errorf("foreign host was contacted %d times", evil)
	}
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if got, _ := os.ReadFile(exe); string(got) != "OLD" || len(entries) != 1 {
		t.Errorf("files changed: %v", entries)
	}
}

func TestNoticeKeepsConcurrentPushState(t *testing.T) {
	t.Setenv("DEVLETS_CONFIG_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A push saves state while Notice waits on the network.
		st, _ := store.LoadState()
		st.PushFailures = 7
		st.LastPush.At = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		_ = store.SaveState(st)
		fmt.Fprint(w, `{"tag_name":"v2.0.0","assets":[]}`)
	}))
	defer srv.Close()
	setup(t, srv, "1.0.0")
	var out bytes.Buffer
	Notice(&out, time.Now())
	st, _ := store.LoadState()
	if st.PushFailures != 7 || st.LastPush.At.IsZero() {
		t.Errorf("push state clobbered: %+v", st)
	}
	if st.UpdateCheckedAt.IsZero() {
		t.Errorf("check time not saved")
	}
}

func assertUntouched(t *testing.T, exe string) {
	t.Helper()
	got, _ := os.ReadFile(exe)
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if string(got) != "OLD" || len(entries) != 1 {
		t.Errorf("binary = %q, files = %v; want an untouched binary", got, entries)
	}
}

func TestApplyWaitsForSiteManifest(t *testing.T) {
	a := archiveFor(t, "NEW")
	srv := fakeReleaseManifest(t, "v9.9.9", a, a, http.StatusOK, manifestFor("0.1.0", a))
	exe := setup(t, srv, "0.1.0")
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not confirmed by getdevlets.com yet") {
		t.Fatalf("want a not-confirmed error, got %v", err)
	}
	assertUntouched(t, exe)
}

// The release was tampered with and checksums.txt was rewritten with it; only
// the site's manifest still has the real hash.
func TestApplyRefusesManifestMismatch(t *testing.T) {
	a := archiveFor(t, "NEW")
	real := archiveFor(t, "REAL")
	srv := fakeReleaseManifest(t, "v1.2.0", a, a, http.StatusOK, manifestFor("1.2.0", real))
	exe := setup(t, srv, "1.1.0")
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "getdevlets.com") {
		t.Fatalf("want a manifest mismatch error, got %v", err)
	}
	assertUntouched(t, exe)
}

func TestApplyNeedsManifest(t *testing.T) {
	a := archiveFor(t, "NEW")
	srv := fakeReleaseManifest(t, "v1.2.0", a, a, http.StatusNotFound, "not found")
	exe := setup(t, srv, "1.1.0")
	if err := Apply(context.Background()); err == nil {
		t.Fatal("Apply installed without a manifest")
	}
	assertUntouched(t, exe)
}

func TestCheckHostAllowsSite(t *testing.T) {
	if err := checkHost("https://getdevlets.com/relay/release.json"); err != nil {
		t.Errorf("site refused: %v", err)
	}
	for _, u := range []string{"http://getdevlets.com/relay/release.json", "https://evil.getdevlets.com.example/x", "https://getdevlets.com.evil.test/x"} {
		if err := checkHost(u); err == nil {
			t.Errorf("%s allowed", u)
		}
	}
}

// zipWith builds a Windows zip holding the given files.
func zipWith(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, _ := zw.Create(name)
		w.Write([]byte(content))
	}
	zw.Close()
	return buf.Bytes()
}

func windowsOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
}

func companionPath(exe string) string { return filepath.Join(filepath.Dir(exe), companionName) }

func TestApplyReplacesBothOnWindows(t *testing.T) {
	windowsOnly(t)
	a := zipWith(t, map[string]string{"devlets.exe": "NEW", companionName: "NEWW"})
	srv := fakeRelease(t, "v1.2.0", a, a)
	exe := setup(t, srv, "1.1.0")
	if err := os.WriteFile(companionPath(exe), []byte("OLDW"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "NEW" {
		t.Errorf("devlets.exe = %q", got)
	}
	if got, _ := os.ReadFile(companionPath(exe)); string(got) != "NEWW" {
		t.Errorf("devletsw.exe = %q", got)
	}
	CleanupOld()
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if len(entries) != 2 {
		t.Errorf("leftover files: %v", entries)
	}
}

func TestApplyWithoutCompanionStillWorks(t *testing.T) {
	windowsOnly(t)
	a := zipWith(t, map[string]string{"devlets.exe": "NEW"})
	srv := fakeRelease(t, "v1.2.0", a, a)
	exe := setup(t, srv, "1.1.0")
	if err := Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "NEW" {
		t.Errorf("devlets.exe = %q", got)
	}
	if _, err := os.Stat(companionPath(exe)); err == nil {
		t.Error("devletsw.exe appeared from nowhere")
	}
}

func TestFetchCompanionWhenPinned(t *testing.T) {
	windowsOnly(t)
	a := zipWith(t, map[string]string{"devlets.exe": "NEW", companionName: "NEWW"})
	srv := fakeRelease(t, "v0.3.0", a, a)
	exe := setup(t, srv, "0.3.0")
	if err := FetchCompanion(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(companionPath(exe)); string(got) != "NEWW" {
		t.Errorf("devletsw.exe = %q", got)
	}
	if got, _ := os.ReadFile(exe); string(got) != "OLD" {
		t.Errorf("devlets.exe changed to %q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if len(entries) != 2 {
		t.Errorf("leftover files: %v", entries)
	}
}

func TestFetchCompanionRefusesOtherVersion(t *testing.T) {
	windowsOnly(t)
	a := zipWith(t, map[string]string{"devlets.exe": "NEW", companionName: "NEWW"})
	srv := fakeRelease(t, "v0.3.1", a, a)
	exe := setup(t, srv, "0.3.0")
	err := FetchCompanion(context.Background())
	if !errors.Is(err, ErrNotPinned) {
		t.Fatalf("want ErrNotPinned, got %v", err)
	}
	assertUntouched(t, exe)
}

func TestFetchCompanionChecksHash(t *testing.T) {
	windowsOnly(t)
	a := zipWith(t, map[string]string{"devlets.exe": "NEW", companionName: "NEWW"})
	other := zipWith(t, map[string]string{"devlets.exe": "X"})
	srv := fakeReleaseManifest(t, "v0.3.0", a, a, http.StatusOK, manifestFor("0.3.0", other))
	exe := setup(t, srv, "0.3.0")
	if err := FetchCompanion(context.Background()); err == nil {
		t.Fatal("want an error for a hash the site does not pin")
	}
	assertUntouched(t, exe)
}

// Upgrading from a release that shipped no companion: it is created.
func TestApplyAddsMissingCompanion(t *testing.T) {
	windowsOnly(t)
	a := zipWith(t, map[string]string{"devlets.exe": "NEW", companionName: "NEWW"})
	srv := fakeRelease(t, "v1.2.0", a, a)
	exe := setup(t, srv, "1.1.0")
	if err := Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(companionPath(exe)); string(got) != "NEWW" {
		t.Errorf("devletsw.exe = %q", got)
	}
}

func TestCachedNotice(t *testing.T) {
	old := Current
	t.Cleanup(func() { Current = old })
	Current = "0.3.0"
	cases := []struct {
		latest string
		want   bool
	}{{"0.3.1", true}, {"0.3.0", false}, {"0.2.9", false}, {"", false}}
	for _, c := range cases {
		var out bytes.Buffer
		CachedNotice(&out, &store.State{LatestVersion: c.latest})
		got := out.String()
		if c.want && got != "devlets 0.3.1 is available (you have 0.3.0). Run devlets update.\n" {
			t.Errorf("latest %q: got %q", c.latest, got)
		}
		if !c.want && got != "" {
			t.Errorf("latest %q: got %q", c.latest, got)
		}
	}
	Current = "dev"
	var out bytes.Buffer
	CachedNotice(&out, &store.State{LatestVersion: "9.9.9"})
	if out.Len() != 0 {
		t.Errorf("dev build printed %q", out.String())
	}
}
