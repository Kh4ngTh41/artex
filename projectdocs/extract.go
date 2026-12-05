// Ported from AntiFox (AGPL-3.0), knowledge/extract.go

// Package projectdocs extracts plain text from the project documents an
// operator attaches to a task (authorization letter, scope, scoring rules,
// credentials). Everything runs in process and in pure Go: unlike the AntiFox
// original, no python subprocess is started, so an upload never executes a
// parser outside the sandbox model. Text formats are read as is; .docx is read
// from its zip/XML; .pdf gets a best-effort extractor for the common case
// (uncompressed or Flate-compressed content streams with simple fonts).
package projectdocs

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Extraction limits. They bound the work a hostile file can cause.
const (
	// MaxUploadBytes caps one uploaded file.
	MaxUploadBytes = 10 << 20
	// MaxTextBytes caps the extracted text kept for one document; longer text
	// is cut at a rune boundary and the result is marked Truncated.
	MaxTextBytes = 256 << 10
	// maxInflateBytes caps the decompressed bytes read from the docx body, and
	// from all the streams of one PDF together (zip bomb / Flate bomb guard).
	maxInflateBytes = 32 << 20
	// maxPDFStreams caps how many PDF streams are inflated.
	maxPDFStreams = 4096
)

// ErrUnsupported is returned for an extension outside AllowedExt.
var ErrUnsupported = errors.New("unsupported file type (accepted: .md .txt .csv .json .yaml .yml .docx .pdf)")

// ErrNoText is returned when a supported file yields no usable text.
var ErrNoText = errors.New("no text could be extracted from the document")

// AllowedExt is the extension allowlist (lower case, with the dot).
var AllowedExt = map[string]bool{
	".md": true, ".markdown": true, ".txt": true, ".text": true, ".log": true,
	".csv": true, ".json": true, ".yaml": true, ".yml": true,
	".docx": true, ".pdf": true,
}

// Result is the outcome of one extraction.
type Result struct {
	Text      string
	Truncated bool   // text was cut at MaxTextBytes
	Note      string // a caveat shown to the operator ("" when none)
}

// Ext returns the lower-cased extension of a file name, path components removed.
func Ext(name string) string {
	return strings.ToLower(filepath.Ext(filepath.Base(name)))
}

// Extract returns the plain text of an uploaded document. name only selects the
// format by extension; nothing is written to disk.
func Extract(name string, raw []byte) (Result, error) {
	if len(raw) > MaxUploadBytes {
		return Result{}, fmt.Errorf("file is larger than %d MiB", MaxUploadBytes>>20)
	}
	var (
		text string
		note string
		err  error
	)
	switch ext := Ext(name); {
	case !AllowedExt[ext]:
		return Result{}, ErrUnsupported
	case ext == ".docx":
		text, err = extractDOCX(raw)
	case ext == ".pdf":
		text, note, err = extractPDF(raw)
	default:
		text = decodeText(raw)
	}
	if err != nil {
		return Result{}, err
	}
	text = clean(text)
	if strings.TrimSpace(text) == "" {
		return Result{}, ErrNoText
	}
	res := Result{Text: text, Note: note}
	if len(res.Text) > MaxTextBytes {
		res.Text = TruncateUTF8(res.Text, MaxTextBytes)
		res.Truncated = true
	}
	return res, nil
}

// TruncateUTF8 cuts s to at most n bytes without splitting a rune.
func TruncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// decodeText returns raw as valid UTF-8: a UTF-8 BOM is dropped, UTF-16 with a
// BOM is decoded, and any other invalid byte becomes U+FFFD. (AntiFox fell back
// to GBK; that turns Latin-1 text into CJK noise, so it is not ported.)
func decodeText(raw []byte) string {
	switch {
	case bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}):
		raw = raw[3:]
	case bytes.HasPrefix(raw, []byte{0xFF, 0xFE}):
		return decodeUTF16(raw[2:], false)
	case bytes.HasPrefix(raw, []byte{0xFE, 0xFF}):
		return decodeUTF16(raw[2:], true)
	}
	return strings.ToValidUTF8(string(raw), "�")
}

func decodeUTF16(b []byte, bigEndian bool) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(u))
}

// clean makes text safe for a Postgres TEXT column and a prompt: valid UTF-8,
// no NUL or other C0 control bytes except tab and newline, CRLF folded, runs
// of blank lines squeezed.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(len(s))
	blank := 0
	for _, r := range s {
		switch {
		case r == '\r':
			r = '\n'
		case r == '\t' || r == '\n':
		case r < 0x20 || r == 0x7f:
			continue
		}
		if r == '\n' {
			blank++
			if blank > 2 {
				continue
			}
		} else {
			blank = 0
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// ---- docx ----

// extractDOCX reads word/document.xml: paragraph text, tabs and breaks, table
// rows as "cell | cell" lines.
func extractDOCX(raw []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", errors.New("not a valid .docx file (zip): " + err.Error())
	}
	var doc *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			doc = f
			break
		}
	}
	if doc == nil {
		return "", errors.New("not a valid .docx file: word/document.xml is missing")
	}
	if doc.UncompressedSize64 > maxInflateBytes {
		return "", fmt.Errorf(".docx body is larger than %d MiB uncompressed", maxInflateBytes>>20)
	}
	rc, err := doc.Open()
	if err != nil {
		return "", errors.New("read .docx body: " + err.Error())
	}
	defer rc.Close()
	return docxText(io.LimitReader(rc, maxInflateBytes))
}

func docxText(r io.Reader) (string, error) {
	dec := xml.NewDecoder(r)
	dec.Strict = false
	var b strings.Builder
	inText := false
	cellOpen := false
	pendingSpace := false // paragraph break inside a table cell, written lazily
	inTabStops := 0       // inside w:tabs (tab-stop definitions, not tab characters)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if b.Len() > 0 {
				break // keep what was read from a truncated or damaged body
			}
			return "", errors.New("parse .docx body: " + err.Error())
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "t":
				inText = true
			case "tabs":
				inTabStops++
			case "tab":
				if inTabStops == 0 {
					b.WriteByte('\t')
				}
			case "br", "cr":
				b.WriteByte('\n')
			case "tc":
				pendingSpace = false
				if cellOpen {
					b.WriteString(" | ")
				}
				cellOpen = true
			case "tr":
				cellOpen = false
			}
		case xml.EndElement:
			switch el.Name.Local {
			case "t":
				inText = false
			case "tabs":
				if inTabStops > 0 {
					inTabStops--
				}
			case "p":
				if !cellOpen {
					b.WriteByte('\n')
				} else {
					pendingSpace = true
				}
			case "tr":
				cellOpen = false
				pendingSpace = false
				b.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				if pendingSpace {
					b.WriteByte(' ')
					pendingSpace = false
				}
				b.Write(el)
			}
		}
	}
	return b.String(), nil
}
