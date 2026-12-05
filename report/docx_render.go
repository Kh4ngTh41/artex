// Ported from AntiFox (AGPL-3.0), report/docx.go
package report

// Renders a Doc to .docx with the embedded python-docx builder. The builder
// ships inside the binary; each run writes it, the input JSON and the logo into
// a private temp directory and runs python3 on them with a fixed argv (no
// shell), isolated mode (-I: no PYTHON* variables, no user site, no script-dir
// imports from the cwd) and a minimal environment, so none of the server's
// secrets reach the child. The builder only opens files inside that directory.

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

//go:embed pybuilder/report_builder.py
var reportBuilderPy []byte

// ErrPythonMissing means no python3 interpreter was found.
var ErrPythonMissing = errors.New("python3 was not found: .docx reports need python3 with python-docx installed")

// ErrPythonDocxMissing means python3 runs but cannot import python-docx.
var ErrPythonDocxMissing = errors.New("python-docx is not installed: install it for the server's python3 (`pip install python-docx` or the python3-docx package), or set ARTEX_REPORT_PYTHON to an interpreter that has it")

// renderTimeout bounds one builder run.
const renderTimeout = 3 * time.Minute

// docxBuilderExitNoDocx is the builder's exit status when `import docx` fails.
const docxBuilderExitNoDocx = 3

// childEnv is the whole environment of the python child.
func childEnv(home string) []string {
	return []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + home,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
	}
}

// pythonCandidates lists the interpreters to try, in order: ARTEX_REPORT_PYTHON,
// python3 on PATH, then the system and /usr/local interpreters (in the image
// /usr/local/bin/python3 and Debian's /usr/bin/python3 are different pythons).
func pythonCandidates() []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		if fi, err := os.Stat(p); err != nil || fi.IsDir() {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if p := strings.TrimSpace(os.Getenv("ARTEX_REPORT_PYTHON")); p != "" {
		if abs, err := exec.LookPath(p); err == nil {
			add(abs)
		}
		return out // an explicit choice is not second-guessed
	}
	if p, err := exec.LookPath("python3"); err == nil {
		add(p)
	}
	add("/usr/local/bin/python3")
	add("/usr/bin/python3")
	return out
}

func canImportDocx(ctx context.Context, py string) bool {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, py, "-I", "-c", "import docx")
	cmd.Env = childEnv(os.TempDir())
	cmd.Dir = os.TempDir()
	return cmd.Run() == nil
}

// FindPython returns the first candidate interpreter that can import
// python-docx, or ErrPythonDocxMissing / ErrPythonMissing.
func FindPython(ctx context.Context) (string, error) {
	cands := pythonCandidates()
	if len(cands) == 0 {
		return "", ErrPythonMissing
	}
	for _, p := range cands {
		if canImportDocx(ctx, p) {
			return p, nil
		}
	}
	return "", ErrPythonDocxMissing
}

// RenderDocx renders doc to .docx bytes with the given interpreter. logo is
// optional (PNG or JPEG bytes).
func RenderDocx(ctx context.Context, python string, doc *Doc, logo []byte, logoMime string) ([]byte, error) {
	if python == "" {
		return nil, ErrPythonMissing
	}
	dir, err := os.MkdirTemp("", "artex-report-")
	if err != nil {
		return nil, fmt.Errorf("create report work dir: %w", err)
	}
	defer os.RemoveAll(dir)

	d := *doc
	d.Meta.LogoPath = ""
	if len(logo) > 0 {
		ext := ".png"
		if logoMime == "image/jpeg" {
			ext = ".jpg"
		}
		lp := filepath.Join(dir, "logo"+ext)
		if err := os.WriteFile(lp, logo, 0o600); err != nil {
			return nil, fmt.Errorf("write logo: %w", err)
		}
		d.Meta.LogoPath = lp
	}
	data, err := json.Marshal(&d)
	if err != nil {
		return nil, fmt.Errorf("encode report input: %w", err)
	}
	builder := filepath.Join(dir, "report_builder.py")
	in := filepath.Join(dir, "input.json")
	out := filepath.Join(dir, "report.docx")
	if err := os.WriteFile(builder, reportBuilderPy, 0o600); err != nil {
		return nil, fmt.Errorf("write report builder: %w", err)
	}
	if err := os.WriteFile(in, data, 0o600); err != nil {
		return nil, fmt.Errorf("write report input: %w", err)
	}

	cctx, cancel := context.WithTimeout(ctx, renderTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, python, "-I", builder, in, out)
	cmd.Env = childEnv(dir)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stdout = &stderr
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == docxBuilderExitNoDocx {
			return nil, ErrPythonDocxMissing
		}
		if cctx.Err() != nil {
			return nil, fmt.Errorf("the .docx builder timed out after %s", renderTimeout)
		}
		return nil, fmt.Errorf("the .docx builder failed (%v): %s", err, lastLines(stderr.String(), 8, 2000))
	}
	b, err := os.ReadFile(out)
	if err != nil {
		return nil, fmt.Errorf("the .docx builder produced no file: %w", err)
	}
	if len(b) < 4 || string(b[:2]) != "PK" {
		return nil, errors.New("the .docx builder produced an invalid file")
	}
	return b, nil
}

// lastLines keeps the tail of a traceback for the error message.
func lastLines(s string, n, maxBytes int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxBytes {
		out = out[len(out)-maxBytes:]
	}
	return out
}
