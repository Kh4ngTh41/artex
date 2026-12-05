package report

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// readDocxPart returns one part of a .docx (a zip).
func readDocxPart(t *testing.T, b []byte, name string) string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	for _, f := range zr.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			data, _ := io.ReadAll(rc)
			return string(data)
		}
	}
	t.Fatalf("%s missing from the docx", name)
	return ""
}

// Renders a real .docx when python3 with python-docx is available (set
// ARTEX_REPORT_PYTHON to point at one); skipped otherwise.
func TestRenderDocx(t *testing.T) {
	py, err := FindPython(context.Background())
	if err != nil {
		t.Skipf("no python3 with python-docx: %v", err)
	}
	keep, _ := SelectReportable(sampleFindings())
	// Control characters from a target response must not break the builder.
	keep[1].Steps[1].Response = "HTTP/1.1 302 Found\nX-Weird: a\x01b\x1f"
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var logo bytes.Buffer
	if err := png.Encode(&logo, img); err != nil {
		t.Fatal(err)
	}
	for _, loc := range DocxLocales {
		doc := BuildDoc(DocxInput{Locale: loc, Issuer: "Red Team", ProjectName: "Portal", GeneratedAt: time.Now(), Findings: keep,
			Narratives: map[int64]Narrative{12: {Title: "SQL Injection", CVSSVector: "AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}}})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		b, err := RenderDocx(ctx, py, doc, logo.Bytes(), "image/png")
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", loc, err)
		}
		body := readDocxPart(t, b, "word/document.xml")
		for _, want := range []string{"SQL Injection", "Reflected XSS in search", "TOC \\o", "Portal", "app.example.com/login", "9.8", "r:embed"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: document.xml lacks %q", loc, want)
			}
		}
		var footer string
		for _, part := range []string{"word/footer1.xml", "word/footer2.xml"} {
			zr, _ := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			for _, f := range zr.File {
				if f.Name == part {
					footer += readDocxPart(t, b, part)
				}
			}
		}
		if !strings.Contains(footer, "PAGE") || !strings.Contains(footer, "NUMPAGES") {
			t.Errorf("%s: footer lacks page fields", loc)
		}
		if !strings.Contains(readDocxPart(t, b, "word/settings.xml"), "updateFields") {
			t.Errorf("%s: settings lack updateFields", loc)
		}
	}
}

// A python3 without python-docx yields ErrPythonDocxMissing, not a traceback.
func TestRenderDocxReportsMissingDocx(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	if canImportDocx(context.Background(), py) {
		t.Skip("python3 has python-docx")
	}
	_, err = RenderDocx(context.Background(), py, BuildDoc(DocxInput{}), nil, "")
	if !errors.Is(err, ErrPythonDocxMissing) {
		t.Fatalf("err = %v, want ErrPythonDocxMissing", err)
	}
	t.Setenv("ARTEX_REPORT_PYTHON", py)
	if _, err := FindPython(context.Background()); !errors.Is(err, ErrPythonDocxMissing) {
		t.Fatalf("FindPython = %v", err)
	}
	t.Setenv("ARTEX_REPORT_PYTHON", "/nonexistent/python3")
	if _, err := FindPython(context.Background()); !errors.Is(err, ErrPythonMissing) {
		t.Fatalf("FindPython missing = %v", err)
	}
}

func TestRenderDocxNeedsPython(t *testing.T) {
	if _, err := RenderDocx(context.Background(), "", &Doc{}, nil, ""); !errors.Is(err, ErrPythonMissing) {
		t.Fatalf("err = %v", err)
	}
}
