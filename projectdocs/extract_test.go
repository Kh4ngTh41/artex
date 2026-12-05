package projectdocs

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestExtractTextFormats(t *testing.T) {
	for _, name := range []string{"scope.md", "a.txt", "rules.csv", "x.json", "c.yaml", "c.yml", "README.MARKDOWN"} {
		res, err := Extract(name, []byte("in scope: app.example.com\r\nout: admin\x00.example.com\n"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Text != "in scope: app.example.com\nout: admin.example.com" {
			t.Fatalf("%s: text %q", name, res.Text)
		}
	}
}

func TestExtractRejects(t *testing.T) {
	for _, name := range []string{"a.exe", "a.html", "noext", "a.docx.sh", "a.doc"} {
		if _, err := Extract(name, []byte("hello")); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%s: want ErrUnsupported, got %v", name, err)
		}
	}
	if _, err := Extract("blank.txt", []byte(" \n\t\n")); !errors.Is(err, ErrNoText) {
		t.Fatalf("blank: want ErrNoText, got %v", err)
	}
	if _, err := Extract("big.txt", make([]byte, MaxUploadBytes+1)); err == nil {
		t.Fatal("oversized upload must be refused")
	}
}

func TestExtractInvalidUTF8AndBOM(t *testing.T) {
	res, err := Extract("a.txt", []byte{'o', 'k', 0xff, 0xfe, 'x'})
	if err != nil || !utf8.ValidString(res.Text) || !strings.HasPrefix(res.Text, "ok") {
		t.Fatalf("invalid UTF-8 must be cleaned: %q %v", res.Text, err)
	}
	res, err = Extract("a.txt", append([]byte{0xEF, 0xBB, 0xBF}, "bom"...))
	if err != nil || res.Text != "bom" {
		t.Fatalf("UTF-8 BOM: %q %v", res.Text, err)
	}
	// UTF-16LE with BOM.
	res, err = Extract("a.txt", []byte{0xFF, 0xFE, 'h', 0, 'i', 0})
	if err != nil || res.Text != "hi" {
		t.Fatalf("UTF-16: %q %v", res.Text, err)
	}
}

func TestExtractTruncatesAtRuneBoundary(t *testing.T) {
	raw := []byte(strings.Repeat("é", MaxTextBytes)) // 2 bytes each
	res, err := Extract("long.txt", raw)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Text) > MaxTextBytes || !utf8.ValidString(res.Text) {
		t.Fatalf("truncated=%v len=%d valid=%v", res.Truncated, len(res.Text), utf8.ValidString(res.Text))
	}
}

func makeDOCX(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>%s</w:body></w:document>`, body)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractDOCX(t *testing.T) {
	raw := makeDOCX(t, `<w:p><w:pPr><w:tabs><w:tab w:val="left" w:pos="720"/></w:tabs></w:pPr><w:r><w:t>Authorization letter</w:t></w:r></w:p>`+
		`<w:p><w:r><w:t xml:space="preserve">Target: </w:t></w:r><w:r><w:t>app.example.com</w:t></w:r><w:r><w:tab/><w:t>until 2027</w:t></w:r></w:p>`+
		`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>host</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>allowed</w:t></w:r></w:p></w:tc></w:tr>`+
		`<w:tr><w:tc><w:p><w:r><w:t>10.0.0.0/24</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>yes</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`)
	res, err := Extract("Letter.DOCX", raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Text, "Authorization letter") {
		t.Fatalf("a tab-stop definition must not become a tab: %q", res.Text[:30])
	}
	for _, want := range []string{"Authorization letter\n", "Target: app.example.com\tuntil 2027", "host | allowed", "10.0.0.0/24 | yes"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("docx text missing %q:\n%s", want, res.Text)
		}
	}
}

func TestExtractDOCXInvalid(t *testing.T) {
	if _, err := Extract("a.docx", []byte("not a zip")); err == nil {
		t.Fatal("non-zip docx must fail")
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, _ = zw.Create("other.xml")
	_ = zw.Close()
	if _, err := Extract("a.docx", buf.Bytes()); err == nil || !strings.Contains(err.Error(), "document.xml") {
		t.Fatalf("docx without body: %v", err)
	}
}

// pdfWith builds a minimal PDF around one content stream.
func pdfWith(content []byte, flate bool) []byte {
	dict := fmt.Sprintf("<< /Length %d >>", len(content))
	if flate {
		var z bytes.Buffer
		zw := zlib.NewWriter(&z)
		_, _ = zw.Write(content)
		_ = zw.Close()
		content = z.Bytes()
		dict = fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>", len(content))
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n")
	b.WriteString("4 0 obj " + dict + "\nstream\n")
	b.Write(content)
	b.WriteString("\nendstream\nendobj\ntrailer << /Root 1 0 R >>\n%%EOF\n")
	return b.Bytes()
}

func TestExtractPDF(t *testing.T) {
	content := []byte("BT /F1 12 Tf 72 712 Td (Scope: app.example.com) Tj 0 -14 Td [(Out of )-300(scope: admin \\(prod\\))] TJ T* (Rate limit 5 rps) ' ET")
	for _, flate := range []bool{false, true} {
		res, err := Extract("scope.pdf", pdfWith(content, flate))
		if err != nil {
			t.Fatalf("flate=%v: %v", flate, err)
		}
		for _, want := range []string{"Scope: app.example.com", "Out of  scope: admin (prod)", "Rate limit 5 rps"} {
			if !strings.Contains(res.Text, want) {
				t.Fatalf("flate=%v: missing %q in %q", flate, want, res.Text)
			}
		}
		if res.Note == "" {
			t.Fatal("pdf extraction must carry the best-effort note")
		}
	}
}

func TestExtractPDFRefusals(t *testing.T) {
	if _, err := Extract("a.pdf", []byte("hello")); err == nil {
		t.Fatal("non-PDF must fail")
	}
	enc := pdfWith([]byte("BT (x) Tj ET"), false)
	enc = bytes.Replace(enc, []byte("trailer <<"), []byte("trailer << /Encrypt 9 0 R"), 1)
	if _, err := Extract("a.pdf", enc); err == nil || !strings.Contains(err.Error(), "encrypted") {
		t.Fatalf("encrypted PDF: %v", err)
	}
	// Glyph ids (CID font without ToUnicode) are not text.
	cid := pdfWith([]byte("BT <0012001300140015001600170018> Tj ET"), true)
	if _, err := Extract("a.pdf", cid); err == nil {
		t.Fatal("glyph-id-only PDF must report no extractable text")
	}
	// No content stream at all (scanned image).
	img := []byte("%PDF-1.4\n5 0 obj << /Subtype /Image /Length 3 >>\nstream\nabc\nendstream\nendobj\n")
	if _, err := Extract("a.pdf", img); err == nil {
		t.Fatal("image-only PDF must report no extractable text")
	}
}

func TestTruncateUTF8(t *testing.T) {
	if got := TruncateUTF8("héllo", 2); got != "h" {
		t.Fatalf("got %q", got)
	}
	if got := TruncateUTF8("abc", 10); got != "abc" {
		t.Fatalf("got %q", got)
	}
	if got := TruncateUTF8("abc", 0); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestKinds(t *testing.T) {
	for _, k := range Kinds {
		if !ValidKind(k) {
			t.Fatalf("%s invalid", k)
		}
	}
	if ValidKind("secret") || ValidKind("") {
		t.Fatal("unknown kinds must be invalid")
	}
	if KindRank(KindAuthorization) >= KindRank(KindOther) || KindRank("x") != len(Kinds) {
		t.Fatal("kind rank order")
	}
}
