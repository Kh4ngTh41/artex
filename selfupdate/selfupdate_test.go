package selfupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// fakeBinary is a shell script that behaves like `artex -h` (exit 0) and
// prints its version, so a test can tell which file is installed.
func fakeBinary(version string, ok bool) []byte {
	code := 0
	if !ok {
		code = 1
	}
	return []byte(fmt.Sprintf("#!/bin/sh\necho artex %s\nexit %d\n", version, code))
}

func zipWith(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("artex-v9.9.9-x/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeRelease serves /repos/<repo>/releases/latest, the archive and
// SHA256SUMS. sums overrides the manifest when not empty.
type fakeRelease struct {
	srv     *httptest.Server
	archive []byte
	sums    string
	tag     string
}

func newFakeRelease(t *testing.T, tag string, archive []byte) *fakeRelease {
	t.Helper()
	f := &fakeRelease{archive: archive, tag: tag}
	asset := AssetName(tag, runtime.GOOS, runtime.GOARCH)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/artex/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		_ = json.NewEncoder(w).Encode(Release{TagName: f.tag, Assets: []Asset{
			{Name: asset, URL: base + "/dl/" + asset, Size: int64(len(f.archive))},
			{Name: "SHA256SUMS", URL: base + "/dl/SHA256SUMS"},
		}})
	})
	mux.HandleFunc("GET /dl/SHA256SUMS", func(w http.ResponseWriter, _ *http.Request) {
		if f.sums != "" {
			_, _ = w.Write([]byte(f.sums))
			return
		}
		sum := sha256.Sum256(f.archive)
		fmt.Fprintf(w, "%s  %s\n%s  other.zip\n", hex.EncodeToString(sum[:]), asset, strings.Repeat("0", 64))
	})
	mux.HandleFunc("GET /dl/"+asset, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(f.archive) })
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRelease) updater() *Updater {
	srvURL, _ := url.Parse(f.srv.URL)
	return &Updater{
		Repo:    "acme/artex",
		APIBase: f.srv.URL,
		Client:  f.srv.Client(),
		// Same shape as production: one allowed host.
		CheckURL: func(u *url.URL) error {
			if u.Host != srvURL.Host {
				return fmt.Errorf("refusing host %s", u.Host)
			}
			return nil
		},
	}
}

// install puts a fake current binary in a temp dir and returns its paths.
func install(t *testing.T, version string) Paths {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake binaries are shell scripts")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "artex")
	if err := os.WriteFile(exe, fakeBinary(version, true), 0o755); err != nil {
		t.Fatal(err)
	}
	return PathsFor(exe)
}

func installedVersion(t *testing.T, p Paths) string {
	t.Helper()
	b, err := os.ReadFile(p.Current)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "echo artex "); ok {
			return v
		}
	}
	return ""
}

// The whole upgrade against a fake release server: check, stage with a
// verified checksum, swap at the next start, confirm, then roll back on
// request.
func TestUpgradeStagesSwapsAndRollsBack(t *testing.T) {
	p := install(t, "1.0.0")
	f := newFakeRelease(t, "v1.1.0", zipWith(t, "artex", fakeBinary("1.1.0", true)))
	u := f.updater()
	rel, err := u.FetchLatest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cmp, ok := CompareVersions("1.0.0", rel.TagName); !ok || cmp != -1 {
		t.Fatalf("CompareVersions = %d %v", cmp, ok)
	}
	var phases []Phase
	if err := u.Stage(context.Background(), rel, "1.0.0", p, func(ph Phase, _ int, _ string) { phases = append(phases, ph) }); err != nil {
		t.Fatal(err)
	}
	if phases[len(phases)-1] != PhaseStaged {
		t.Fatalf("phases = %v", phases)
	}
	if installedVersion(t, p) != "1.0.0" {
		t.Fatal("Stage replaced the running binary; only Bootstrap may")
	}
	if _, err := os.Stat(p.New); err != nil {
		t.Fatalf("nothing staged: %v", err)
	}

	// Next start: swap and ask for a restart.
	act, st := Bootstrap(p, nil)
	if act != Restart || !st.Pending || installedVersion(t, p) != "1.1.0" {
		t.Fatalf("Bootstrap = %v %+v, installed %s", act, st, installedVersion(t, p))
	}
	if !HasBackup(p) {
		t.Fatal("no backup kept")
	}
	// The new binary starts: one attempt, then Settle confirms.
	if act, st := Bootstrap(p, nil); act != Continue || !st.Pending {
		t.Fatalf("post-swap Bootstrap = %v %+v", act, st)
	}
	Settle(p)
	if _, err := os.Stat(p.Marker); !os.IsNotExist(err) {
		t.Fatal("Settle left the marker")
	}
	if act, _ := Bootstrap(p, nil); act != Continue {
		t.Fatal("a settled install asked for a restart")
	}

	// Manual rollback restores 1.0.0 and keeps 1.1.0 as the backup.
	if err := Rollback(p, nil); err != nil {
		t.Fatal(err)
	}
	if installedVersion(t, p) != "1.0.0" {
		t.Fatalf("after rollback: %s", installedVersion(t, p))
	}
	b, _ := os.ReadFile(p.Old)
	if !strings.Contains(string(b), "1.1.0") {
		t.Fatal("rollback did not keep the newer version as the backup")
	}
}

// A download whose SHA256 does not match the manifest is refused and
// nothing is staged; so is a release without a manifest entry.
func TestStageRefusesChecksumMismatch(t *testing.T) {
	p := install(t, "1.0.0")
	f := newFakeRelease(t, "v1.1.0", zipWith(t, "artex", fakeBinary("1.1.0", true)))
	asset := AssetName("v1.1.0", runtime.GOOS, runtime.GOARCH)
	f.sums = strings.Repeat("ab", 32) + "  " + asset + "\n"
	u := f.updater()
	rel, err := u.FetchLatest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = u.Stage(context.Background(), rel, "1.0.0", p, nil)
	if err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Fatalf("Stage err = %v, want a SHA256 mismatch", err)
	}
	for _, f := range []string{p.New, p.Sum, p.Marker, p.New + ".zip.part"} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s left behind", f)
		}
	}
	f.sums = strings.Repeat("ab", 32) + "  other.zip\n"
	if err := u.Stage(context.Background(), rel, "1.0.0", p, nil); err == nil || !strings.Contains(err.Error(), "unverified") {
		t.Fatalf("missing manifest entry: err = %v", err)
	}
}

// A binary that fails the smoke test is never staged.
func TestStageRefusesBrokenBinary(t *testing.T) {
	p := install(t, "1.0.0")
	f := newFakeRelease(t, "v1.1.0", zipWith(t, "artex", fakeBinary("1.1.0", false)))
	u := f.updater()
	rel, _ := u.FetchLatest(context.Background())
	if err := u.Stage(context.Background(), rel, "1.0.0", p, nil); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Fatalf("Stage err = %v", err)
	}
	if _, err := os.Stat(p.New); !os.IsNotExist(err) {
		t.Fatal("a broken binary was staged")
	}
}

// A staged file changed after staging fails the second check at start and
// is discarded; the current binary keeps running.
func TestBootstrapDiscardsTamperedStage(t *testing.T) {
	p := install(t, "1.0.0")
	f := newFakeRelease(t, "v1.1.0", zipWith(t, "artex", fakeBinary("1.1.0", true)))
	u := f.updater()
	rel, _ := u.FetchLatest(context.Background())
	if err := u.Stage(context.Background(), rel, "1.0.0", p, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.New, fakeBinary("6.6.6", true), 0o755); err != nil {
		t.Fatal(err)
	}
	act, st := Bootstrap(p, nil)
	if act != Continue || !st.FailedStage || installedVersion(t, p) != "1.0.0" {
		t.Fatalf("Bootstrap = %v %+v, installed %s", act, st, installedVersion(t, p))
	}
	if _, err := os.Stat(p.New); !os.IsNotExist(err) {
		t.Fatal("tampered file kept")
	}
}

// A new binary that never settles is rolled back after maxAttempts starts.
func TestBootstrapRollsBackAfterFailedStarts(t *testing.T) {
	p := install(t, "1.0.0")
	f := newFakeRelease(t, "v1.1.0", zipWith(t, "artex", fakeBinary("1.1.0", true)))
	u := f.updater()
	rel, _ := u.FetchLatest(context.Background())
	if err := u.Stage(context.Background(), rel, "1.0.0", p, nil); err != nil {
		t.Fatal(err)
	}
	if act, _ := Bootstrap(p, nil); act != Restart {
		t.Fatal("no swap")
	}
	for i := range maxAttempts {
		if act, _ := Bootstrap(p, nil); act != Continue {
			t.Fatalf("attempt %d asked for a restart", i+1)
		}
	}
	act, st := Bootstrap(p, nil)
	if act != Restart || !st.RolledBack || installedVersion(t, p) != "1.0.0" {
		t.Fatalf("after %d failed starts: %v %+v, installed %s", maxAttempts, act, st, installedVersion(t, p))
	}
	if _, err := os.Stat(p.Marker); !os.IsNotExist(err) {
		t.Fatal("marker kept after rollback")
	}
}

// Redirects and asset URLs off the allowed host are refused.
func TestUpdaterRefusesForeignHost(t *testing.T) {
	p := install(t, "1.0.0")
	f := newFakeRelease(t, "v1.1.0", zipWith(t, "artex", fakeBinary("1.1.0", true)))
	u := f.updater()
	rel, _ := u.FetchLatest(context.Background())
	for i := range rel.Assets {
		rel.Assets[i].URL = strings.Replace(rel.Assets[i].URL, "127.0.0.1", "localhost", 1)
	}
	if err := u.Stage(context.Background(), rel, "1.0.0", p, nil); err == nil || !strings.Contains(err.Error(), "refusing host") {
		t.Fatalf("Stage err = %v", err)
	}
	// Production check: HTTPS GitHub hosts only.
	for raw, ok := range map[string]bool{
		"https://api.github.com/repos/x/y":               true,
		"https://objects.githubusercontent.com/a":        true,
		"http://api.github.com/repos/x/y":                false,
		"https://evil.example/repos/x/y":                 false,
		"https://api.github.com.evil.example/x/y":        false,
		"https://release-assets.githubusercontent.com/b": true,
	} {
		u, _ := url.Parse(raw)
		if got := githubURLCheck(u) == nil; got != ok {
			t.Errorf("githubURLCheck(%s) allowed=%v, want %v", raw, got, ok)
		}
	}
}

func TestRepoFromEnv(t *testing.T) {
	for v, want := range map[string]string{"": DefaultRepo, "acme/artex": "acme/artex", " acme/a.b-c_d ": "acme/a.b-c_d"} {
		t.Setenv(RepoEnv, v)
		got, err := RepoFromEnv()
		if err != nil || got != want {
			t.Errorf("RepoFromEnv(%q) = %q, %v; want %q", v, got, err, want)
		}
	}
	for _, v := range []string{"acme", "acme/../x", "https://github.com/acme/artex", "acme/artex/extra", "-acme/x"} {
		t.Setenv(RepoEnv, v)
		if got, err := RepoFromEnv(); err == nil {
			t.Errorf("RepoFromEnv(%q) = %q, want an error", v, got)
		}
	}
}

func TestCompareVersionsRejectsDevBuilds(t *testing.T) {
	for _, v := range []string{"dev", "v0.3.7-2-gabc1234", "1.2", ""} {
		if _, ok := CompareVersions(v, "v1.0.0"); ok {
			t.Errorf("%q compared as a release", v)
		}
	}
	if c, ok := CompareVersions("v1.2.3", "1.10.0"); !ok || c != -1 {
		t.Errorf("1.2.3 vs 1.10.0 = %d %v", c, ok)
	}
}

func TestCheckWritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := t.TempDir()
	if err := CheckWritable(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755) //nolint:errcheck
	if err := CheckWritable(dir); err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Fatalf("read-only dir: %v", err)
	}
}
