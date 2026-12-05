// Ported from AntiFox (AGPL-3.0), selfupdate/bootstrap.go

package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Action is what Bootstrap tells main to do.
type Action int

const (
	Continue Action = iota // start the server normally
	Restart                // exit with ExitRestart so the supervisor relaunches
)

// State is how the last upgrade went, for /api/update/status.
type State struct {
	Pending     bool   `json:"pending"`      // swapped, not yet confirmed stable
	RolledBack  bool   `json:"rolled_back"`  // this start rolled back automatically
	FailedStage bool   `json:"failed_stage"` // a staged file failed verification and was discarded
	Detail      string `json:"detail,omitempty"`
}

// Bootstrap runs early in main, before any listener or database:
//
//	artex.new exists     -> verify, swap and ask for a restart; on failure discard it and run on
//	only the marker left -> just swapped: count an attempt, roll back after too many
//	nothing              -> normal start
//
// env is the smoke-test child's environment (nil: the current one).
func Bootstrap(p Paths, env []string) (Action, State) {
	if os.Getenv(smokeEnv) != "" {
		return Continue, State{}
	}
	if _, err := os.Stat(p.New); err == nil {
		return applyStaged(p, env)
	}
	m, ok := readMarker(p.Marker)
	if !ok {
		return Continue, State{}
	}
	return confirmOrRollback(p, m)
}

// applyStaged verifies the staged file and swaps it in, or discards it. This
// is the only place the executable is replaced.
func applyStaged(p Paths, env []string) (Action, State) {
	m, _ := readMarker(p.Marker)
	if err := verifyStaged(p, env); err != nil {
		log.Printf("[update] staged binary failed verification, discarded; keeping the current one: %v", err)
		cleanStaged(p)
		_ = os.Remove(p.Marker)
		return Continue, State{FailedStage: true, Detail: "the new version failed verification and was discarded: " + err.Error()}
	}
	if err := swap(p); err != nil {
		log.Printf("[update] swap failed; keeping the current binary: %v", err)
		cleanStaged(p)
		_ = os.Remove(p.Marker)
		return Continue, State{FailedStage: true, Detail: "swap failed: " + err.Error()}
	}
	m.Attempts = 0
	if m.StagedAt == 0 {
		m.StagedAt = time.Now().Unix()
	}
	if err := writeMarker(p.Marker, m); err != nil {
		log.Printf("[update] write marker failed (no automatic rollback): %v", err)
	}
	log.Printf("[update] swapped in %s, exiting to restart (exit %d)", orUnknown(m.To), ExitRestart)
	return Restart, State{Pending: true}
}

// confirmOrRollback runs on a start after a swap.
func confirmOrRollback(p Paths, m marker) (Action, State) {
	m.Attempts++
	if m.Attempts > maxAttempts {
		if err := rollback(p); err != nil {
			log.Printf("[update] the new version failed %d starts and rollback failed: %v", maxAttempts, err)
			_ = os.Remove(p.Marker)
			return Continue, State{Detail: "the new version failed to start and rollback failed: " + err.Error()}
		}
		log.Printf("[update] the new version failed %d starts; rolled back to %s, exiting to restart (exit %d)", maxAttempts, orUnknown(m.From), ExitRestart)
		_ = os.Remove(p.Marker)
		return Restart, State{RolledBack: true, Detail: fmt.Sprintf("the new version failed to start; rolled back to %s", orUnknown(m.From))}
	}
	if err := writeMarker(p.Marker, m); err != nil {
		log.Printf("[update] write marker failed: %v", err)
	}
	log.Printf("[update] new version starting (attempt %d/%d); confirmed once stable", m.Attempts, maxAttempts)
	return Continue, State{Pending: true}
}

// Settle clears the upgrade marker: the new version has stayed up. main calls
// it SettleDelay after the listener is up.
func Settle(p Paths) {
	if _, ok := readMarker(p.Marker); !ok {
		return
	}
	if err := os.Remove(p.Marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("[update] clear upgrade marker: %v", err)
		return
	}
	log.Printf("[update] new version stable, upgrade confirmed (previous kept as %s)", p.Old)
}

func verifyStaged(p Paths, env []string) error {
	want, err := os.ReadFile(p.Sum)
	if err != nil {
		return fmt.Errorf("read checksum: %w", err)
	}
	got, err := fileSHA256(p.New)
	if err != nil {
		return fmt.Errorf("compute checksum: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(string(want)), got) {
		return errors.New("SHA256 mismatch (corrupt or tampered)")
	}
	return smokeTest(p.New, env)
}

// smokeTest runs the binary with -h, which prints the flags and exits 0, to
// catch a truncated file, the wrong architecture or missing libraries.
func smokeTest(bin string, env []string) error {
	if err := os.Chmod(bin, 0o755); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-h")
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(append([]string{}, env...), smokeEnv+"=1")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return errors.New("smoke test timed out (the new binary does not respond)")
	}
	if err != nil {
		snippet := strings.TrimSpace(string(out))
		if len(snippet) > 300 {
			snippet = snippet[:300] + "..."
		}
		return fmt.Errorf("smoke test failed: %v: %s", err, snippet)
	}
	return nil
}

// swap replaces the current binary with the staged one; renaming a running
// executable is allowed on Unix and Windows.
func swap(p Paths) error {
	if err := os.Remove(p.Old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear old backup %s: %w", p.Old, err)
	}
	if err := os.Rename(p.Current, p.Old); err != nil {
		return fmt.Errorf("back up current: %w", err)
	}
	if err := os.Rename(p.New, p.Current); err != nil {
		if rerr := os.Rename(p.Old, p.Current); rerr != nil {
			return fmt.Errorf("install new failed (%v) and restore failed: %w", err, rerr)
		}
		return fmt.Errorf("install new: %w", err)
	}
	_ = os.Remove(p.Sum)
	return nil
}

// rollback puts the backup back after repeated failed starts.
func rollback(p Paths) error {
	if _, err := os.Stat(p.Old); err != nil {
		return fmt.Errorf("no backup at %s: %w", p.Old, err)
	}
	failed := p.Current + ".failed"
	_ = os.Remove(failed)
	if err := os.Rename(p.Current, failed); err != nil {
		return fmt.Errorf("move the failed version aside: %w", err)
	}
	if err := os.Rename(p.Old, p.Current); err != nil {
		_ = os.Rename(failed, p.Current)
		return fmt.Errorf("restore the old version: %w", err)
	}
	return nil
}

// Rollback goes back to the previous version on request. It only swaps; the
// caller exits with ExitRestart.
func Rollback(p Paths, env []string) error {
	if _, err := os.Stat(p.Old); err != nil {
		return errors.New("no previous version to roll back to (" + p.Old + " missing)")
	}
	cleanStaged(p)
	if err := smokeTest(p.Old, env); err != nil {
		return fmt.Errorf("the previous version does not run, refusing to roll back: %w", err)
	}
	tmp := p.Current + ".swap"
	_ = os.Remove(tmp)
	if err := os.Rename(p.Current, tmp); err != nil {
		return fmt.Errorf("move current aside: %w", err)
	}
	if err := os.Rename(p.Old, p.Current); err != nil {
		_ = os.Rename(tmp, p.Current)
		return fmt.Errorf("install previous version: %w", err)
	}
	if err := os.Rename(tmp, p.Old); err != nil { // kept, so the upgrade can be redone
		log.Printf("[update] keep the rolled-back version as %s: %v", p.Old, err)
	}
	_ = os.Remove(p.Marker)
	return nil
}

// HasBackup reports whether a previous version is there to roll back to.
func HasBackup(p Paths) bool {
	_, err := os.Stat(p.Old)
	return err == nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
