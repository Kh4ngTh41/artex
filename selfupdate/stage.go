// Ported from AntiFox (AGPL-3.0), selfupdate/stage.go

package selfupdate

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"runtime"
	"strings"
	"time"
)

// sumsAsset is the checksum manifest the release workflow attaches.
const sumsAsset = "SHA256SUMS"

// maxBinarySize caps the extracted binary so a malformed zip cannot fill the disk.
const maxBinarySize = 512 << 20

// Phase is a stage of the upgrade.
type Phase string

const (
	PhaseIdle     Phase = "idle"
	PhaseDownload Phase = "downloading"
	PhaseVerify   Phase = "verifying"
	PhaseExtract  Phase = "extracting"
	PhaseStaged   Phase = "staged"
	PhaseFailed   Phase = "failed"
)

// Progress reports upgrade progress. pct is 0-100 while downloading, -1
// otherwise.
type Progress func(ph Phase, pct int, msg string)

// Stage downloads this platform's archive of rel, checks its SHA256 against
// SHA256SUMS, extracts and smoke-tests the binary and stages it as p.New.
// The caller then shuts down and exits with ExitRestart.
func (u *Updater) Stage(ctx context.Context, rel *Release, currentVersion string, p Paths, prog Progress) error {
	return u.stage(ctx, rel, currentVersion, p, runtime.GOOS, runtime.GOARCH, prog)
}

func (u *Updater) stage(ctx context.Context, rel *Release, currentVersion string, p Paths, goos, goarch string, prog Progress) error {
	if prog == nil {
		prog = func(Phase, int, string) {}
	}
	if err := CheckWritable(p.Dir); err != nil {
		return err
	}
	name := AssetName(rel.TagName, goos, goarch)
	asset, ok := rel.FindAsset(name)
	if !ok {
		return fmt.Errorf("this release has no build for %s/%s (missing %s)", goos, goarch, name)
	}

	prog(PhaseDownload, 0, "fetching the checksum manifest")
	sums, err := u.fetchSums(ctx, rel)
	if err != nil {
		return err
	}
	want, ok := sums[name]
	if !ok {
		return fmt.Errorf("%s does not list %s; refusing to install an unverified binary", sumsAsset, name)
	}

	// Temporary files live in the target directory so the final rename stays
	// on one filesystem.
	zipPath := p.New + ".zip.part"
	binPath := p.New + ".part"
	defer func() { _ = os.Remove(zipPath); _ = os.Remove(binPath) }()

	prog(PhaseDownload, 0, fmt.Sprintf("downloading %s (%s)", name, humanSize(asset.Size)))
	got, err := u.download(ctx, asset, zipPath, prog)
	if err != nil {
		return err
	}
	prog(PhaseVerify, -1, "verifying SHA256")
	if !strings.EqualFold(got, want) {
		return fmt.Errorf("SHA256 mismatch: want %s, got %s (corrupt or tampered download)", short(want), short(got))
	}

	prog(PhaseExtract, -1, "extracting and smoke-testing")
	if err := extractBinary(zipPath, binPath); err != nil {
		return err
	}
	if err := smokeTest(binPath, u.SmokeEnv); err != nil {
		return fmt.Errorf("the new binary does not run on this system: %w", err)
	}
	// The staged binary's own digest: the next start checks it again before
	// swapping, in case the file changed in between.
	binSum, err := fileSHA256(binPath)
	if err != nil {
		return fmt.Errorf("checksum new binary: %w", err)
	}
	if err := os.WriteFile(p.Sum, []byte(binSum), 0o600); err != nil {
		return fmt.Errorf("write checksum: %w", err)
	}
	if err := os.Rename(binPath, p.New); err != nil {
		_ = os.Remove(p.Sum)
		return fmt.Errorf("stage new binary: %w", err)
	}
	if err := writeMarker(p.Marker, marker{From: currentVersion, To: strings.TrimPrefix(rel.TagName, "v"), StagedAt: time.Now().Unix()}); err != nil {
		prog(PhaseStaged, -1, "warning: the upgrade marker could not be written; automatic rollback is unavailable")
	}
	prog(PhaseStaged, 100, "new version staged, restarting")
	return nil
}

func (u *Updater) fetchSums(ctx context.Context, rel *Release) (map[string]string, error) {
	asset, ok := rel.FindAsset(sumsAsset)
	if !ok {
		return nil, fmt.Errorf("release has no %s; refusing to upgrade without an integrity check", sumsAsset)
	}
	body, err := u.get(ctx, asset.URL)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", sumsAsset, err)
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", sumsAsset, err)
	}
	out := parseSums(string(raw))
	if len(out) == 0 {
		return nil, fmt.Errorf("%s is empty or unreadable", sumsAsset)
	}
	return out, nil
}

// parseSums reads a sha256sum manifest. A line counts only when its first
// field is a 64-digit hex digest.
func parseSums(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !isHexSHA256(fields[0]) {
			continue
		}
		if name := strings.TrimPrefix(fields[1], "*"); name != "" {
			out[name] = strings.ToLower(fields[0])
		}
	}
	return out
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

func (u *Updater) download(ctx context.Context, a Asset, dst string, prog Progress) (string, error) {
	body, err := u.get(ctx, a.URL)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", a.Name, err)
	}
	defer body.Close()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	pw := &progressWriter{total: a.Size, prog: prog, last: time.Now()}
	// The cap stops a server that never ends the body; a real archive is far
	// smaller (it holds the binary, compressed, plus skills/).
	n, err := io.Copy(io.MultiWriter(f, h, pw), io.LimitReader(body, 2*maxBinarySize+1))
	if err != nil {
		return "", fmt.Errorf("download interrupted: %w", err)
	}
	if n > 2*maxBinarySize {
		return "", fmt.Errorf("download exceeds %s, refusing", humanSize(2*maxBinarySize))
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("flush to disk: %w", err)
	}
	if a.Size > 0 && n != a.Size {
		return "", fmt.Errorf("incomplete download: want %d bytes, got %d", a.Size, n)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (u *Updater) get(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if err := u.checkURL(req.URL); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := u.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

// extractBinary copies the artex executable out of the archive, matched by
// base name so the folder name inside does not matter.
func extractBinary(zipPath, dst string) error {
	want := binaryName()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer zr.Close()
	for _, entry := range zr.File {
		if entry.FileInfo().IsDir() || !strings.EqualFold(path.Base(entry.Name), want) {
			continue
		}
		rc, err := entry.Open()
		if err != nil {
			return fmt.Errorf("read %s: %w", entry.Name, err)
		}
		defer rc.Close()
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			return fmt.Errorf("write new binary: %w", err)
		}
		defer f.Close()
		n, err := io.Copy(f, io.LimitReader(rc, maxBinarySize+1))
		if err != nil {
			return fmt.Errorf("unzip %s: %w", entry.Name, err)
		}
		if n > maxBinarySize {
			return fmt.Errorf("archived binary exceeds %s, refusing", humanSize(maxBinarySize))
		}
		if n == 0 {
			return fmt.Errorf("archived %s is empty", want)
		}
		return f.Sync()
	}
	return fmt.Errorf("%s not found in the release archive", want)
}

// CheckWritable fails early when the program directory is not writable (a
// root-owned /opt/artex under a non-root service), before anything is
// downloaded. It never changes permissions.
func CheckWritable(dir string) error {
	probe, err := os.CreateTemp(dir, ".artex-update-probe-*")
	if err != nil {
		return fmt.Errorf("program directory %s is not writable, so ARTEX cannot update itself; update manually or give the service user write access to that directory: %w", dir, err)
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

type progressWriter struct {
	total   int64
	written int64
	prog    Progress
	last    time.Time
}

func (w *progressWriter) Write(b []byte) (int, error) {
	w.written += int64(len(b))
	if time.Since(w.last) < 300*time.Millisecond {
		return len(b), nil
	}
	w.last = time.Now()
	pct := -1
	if w.total > 0 {
		pct = int(w.written * 100 / w.total)
	}
	w.prog(PhaseDownload, pct, fmt.Sprintf("downloading %s / %s", humanSize(w.written), humanSize(w.total)))
	return len(b), nil
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

func short(sum string) string {
	if len(sum) > 12 {
		return sum[:12] + "..."
	}
	return sum
}
