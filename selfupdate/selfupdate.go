// Ported from AntiFox (AGPL-3.0), selfupdate/selfupdate.go
//
// Package selfupdate upgrades a host install of ARTEX in place: it downloads a
// release archive from GitHub, checks it against the release's SHA256SUMS,
// smoke-tests the binary, stages it next to the executable and, on the next
// start, swaps it in atomically, rolling back when the new binary does not
// come up. Data (PostgreSQL, data/, keys/) is never touched.
//
// The restart is not done by this process. After staging, the server exits
// with ExitRestart (75); the supervisor (start.sh, or systemd with
// RestartForceExitStatus=75) relaunches it and the next start's Bootstrap
// performs the swap. One upgrade spans three starts:
//
//  1. running server: /api/update/apply downloads and verifies, stages artex.new, exits 75
//  2. relaunched old binary: Bootstrap verifies artex.new again, swaps, exits 75
//  3. relaunched new binary: Bootstrap counts an attempt; Settle clears the marker
//     once the server has stayed up for SettleDelay
//
// A failure falls back to the old binary: step 2 discards a bad staged file;
// step 3 rolls the backup back after maxAttempts starts that never settled.
//
// In a container the swap would land in the writable layer and vanish with
// the container, so self-update is disabled there (pull a new image instead).
package selfupdate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultRepo is the release source when ARTEX_UPDATE_REPO is unset.
const DefaultRepo = "Kh4ngTh41/artex"

// RepoEnv names the environment variable that selects the release repository
// (owner/name). It is read once at startup, never from a database setting: a
// source anyone with UI access could change would be a code-execution channel.
const RepoEnv = "ARTEX_UPDATE_REPO"

// ExitRestart is the "relaunch me" exit code (EX_TEMPFAIL). The supervisor
// restarts at once without counting a crash.
const ExitRestart = 75

// maxAttempts is how many starts a freshly swapped binary gets to settle
// before it is rolled back.
const maxAttempts = 3

// SettleDelay is how long the new binary must stay up before the upgrade is
// confirmed.
const SettleDelay = 30 * time.Second

// smokeEnv short-circuits Bootstrap in the smoke-test child, so it never
// applies or rolls back the files being staged.
const smokeEnv = "ARTEX_SELFUPDATE_SMOKE"

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

// RepoFromEnv returns the configured release repository: ARTEX_UPDATE_REPO
// when it is a valid owner/name, DefaultRepo when unset. An invalid value is
// an error, so a typo never silently updates from the default.
func RepoFromEnv() (string, error) {
	v := strings.TrimSpace(os.Getenv(RepoEnv))
	if v == "" {
		return DefaultRepo, nil
	}
	if !repoPattern.MatchString(v) || strings.Contains(v, "..") {
		return "", fmt.Errorf("%s=%q is not a GitHub owner/name", RepoEnv, v)
	}
	return v, nil
}

// binaryName is the executable inside a release archive.
func binaryName() string {
	if isWindows() {
		return "artex.exe"
	}
	return "artex"
}

// AssetName is the release archive for a platform, as build.sh names it:
// artex-<tag>-<os>-<arch>.zip, tag including its leading v.
func AssetName(tag, goos, goarch string) string {
	return fmt.Sprintf("artex-%s-%s-%s.zip", tag, goos, goarch)
}

// Paths are the files one upgrade touches, all beside the executable.
type Paths struct {
	Dir     string // directory holding the executable
	Current string // the running binary                artex
	New     string // staged new version                artex.new
	Sum     string // staged version's sha256 hex       artex.new.sha256
	Old     string // pre-swap backup                   artex.old
	Marker  string // upgrade-state marker              artex.upgrade.json
}

// PathsFor derives the upgrade paths from an executable path.
func PathsFor(exe string) Paths {
	dir := filepath.Dir(exe)
	name := filepath.Base(exe)
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	join := func(suffix string) string { return filepath.Join(dir, stem+suffix+ext) }
	return Paths{
		Dir:     dir,
		Current: exe,
		New:     join(".new"),
		Sum:     join(".new") + ".sha256",
		Old:     join(".old"),
		Marker:  filepath.Join(dir, stem+".upgrade.json"),
	}
}

// ResolvePaths derives the upgrade paths from the running executable.
func ResolvePaths() (Paths, error) {
	exe, err := os.Executable()
	if err != nil {
		return Paths{}, fmt.Errorf("locate executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return PathsFor(exe), nil
}

// marker tracks one swap so a new binary that will not start can be rolled
// back.
type marker struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Attempts int    `json:"attempts"`
	StagedAt int64  `json:"staged_at"`
}

func readMarker(path string) (marker, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return marker{}, false
	}
	var m marker
	if json.Unmarshal(b, &m) != nil {
		return marker{}, false
	}
	return m, true
}

func writeMarker(path string, m marker) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// cleanStaged removes the staged files, so a stale artex.new is not retried.
func cleanStaged(p Paths) {
	_ = os.Remove(p.New)
	_ = os.Remove(p.Sum)
}

// CompareVersions returns -1, 0 or 1 for a<b, a==b, a>b. ok is false when
// either side is not a clean three-part version (a "dev" build or a
// git-describe build such as "v0.3.7-2-gabc1234"): such builds are never
// upgraded over, so local work is not replaced.
func CompareVersions(a, b string) (int, bool) {
	av, aok := parseVersion(a)
	bv, bok := parseVersion(b)
	if !aok || !bok {
		return 0, false
	}
	for i := range 3 {
		if av[i] != bv[i] {
			if av[i] < bv[i] {
				return -1, true
			}
			return 1, true
		}
	}
	return 0, true
}

func parseVersion(s string) ([3]int, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return [3]int{}, false
	}
	var out [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

// InContainer reports whether the process runs in a container (Docker,
// Podman, containerd, Kubernetes).
func InContainer() bool {
	for _, f := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" || os.Getenv("container") != "" {
		return true
	}
	b, err := os.ReadFile("/proc/1/cgroup")
	if err != nil {
		return false
	}
	s := string(b)
	return strings.Contains(s, "docker") || strings.Contains(s, "containerd") || strings.Contains(s, "kubepods") || strings.Contains(s, "libpod")
}

func isWindows() bool { return os.PathSeparator == '\\' }

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown version"
	}
	return s
}
