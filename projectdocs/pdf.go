package projectdocs

import (
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A best-effort PDF text extractor in pure Go, with no dependency. It reads the
// content streams (uncompressed or /FlateDecode), and collects the strings shown
// by the text operators Tj, TJ, ' and " inside BT/ET blocks, starting a new line
// on Td/TD/T*/Tm/ET.
//
// Known limits, reported to the operator through Result.Note or ErrNoText:
//   - no ToUnicode CMap support: fonts with custom encodings or 2-byte CID
//     fonts (Identity-H, common for CJK and some generators) yield no text;
//   - no other filters (LZW, ASCII85, DCT): such streams are skipped;
//   - scanned PDFs (images only) have no text at all;
//   - encrypted PDFs are refused.
//
// For those documents the operator can paste the text into a .txt or .md file.

const pdfNote = "PDF text is extracted best-effort (simple fonts only); check the preview, and upload a .txt or .md copy if text is missing."

var errPDFEncrypted = errors.New("encrypted PDF: remove the password protection or upload the text as .txt/.md")

func extractPDF(raw []byte) (string, string, error) {
	if !bytes.HasPrefix(bytes.TrimLeft(raw, "\x00\t\r\n "), []byte("%PDF")) {
		return "", "", errors.New("not a valid PDF file")
	}
	if bytes.Contains(raw, []byte("/Encrypt")) {
		return "", "", errPDFEncrypted
	}
	var out strings.Builder
	streams := 0
	inflated := 0 // decompressed bytes so far, bounded by maxInflateBytes overall
	rest := raw
	for streams < maxPDFStreams {
		i := bytes.Index(rest, []byte("stream"))
		if i < 0 {
			break
		}
		// "endstream" also contains "stream": skip it.
		if i >= 3 && string(rest[i-3:i]) == "end" {
			rest = rest[i+6:]
			continue
		}
		dict := streamDict(rest[:i])
		body := rest[i+6:]
		// The keyword is followed by CRLF or LF.
		if bytes.HasPrefix(body, []byte("\r\n")) {
			body = body[2:]
		} else if len(body) > 0 && (body[0] == '\n' || body[0] == '\r') {
			body = body[1:]
		}
		end := bytes.Index(body, []byte("endstream"))
		if end < 0 {
			break
		}
		data := body[:end]
		rest = body[end+9:]
		streams++
		if bytes.Contains(dict, []byte("/Image")) || bytes.Contains(dict, []byte("/XRef")) || bytes.Contains(dict, []byte("/ObjStm")) ||
			bytes.Contains(dict, []byte("/FontFile")) || bytes.Contains(dict, []byte("/Length1")) {
			continue
		}
		switch {
		case bytes.Contains(dict, []byte("/FlateDecode")):
			if hasOtherFilter(dict) {
				continue
			}
			if inflated >= maxInflateBytes {
				continue
			}
			dec, err := inflate(data, maxInflateBytes-inflated)
			inflated += len(dec)
			if err != nil && len(dec) == 0 {
				continue
			}
			data = dec
		case bytes.Contains(dict, []byte("/Filter")):
			continue // a filter this extractor does not decode
		}
		if t := contentText(data); t != "" {
			out.WriteString(t)
			out.WriteString("\n")
		}
		if out.Len() > MaxTextBytes*2 {
			break
		}
	}
	text := out.String()
	if !plausibleText(text) {
		return "", "", errors.New("no extractable text in this PDF (scanned image or unsupported font encoding): upload the text as .txt or .md")
	}
	return text, pdfNote, nil
}

// streamDict returns the dictionary text just before a "stream" keyword: from
// the last "<<" that opens it. Bounded to the last 2 KiB.
func streamDict(before []byte) []byte {
	if len(before) > 2048 {
		before = before[len(before)-2048:]
	}
	if j := bytes.LastIndex(before, []byte("obj")); j >= 0 {
		return before[j:]
	}
	return before
}

func hasOtherFilter(dict []byte) bool {
	for _, f := range []string{"/LZWDecode", "/ASCII85Decode", "/ASCIIHexDecode", "/DCTDecode", "/JPXDecode", "/CCITTFaxDecode", "/JBIG2Decode", "/RunLengthDecode"} {
		if bytes.Contains(dict, []byte(f)) {
			return true
		}
	}
	return false
}

func inflate(data []byte, limit int) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	// A truncated or damaged stream still yields what was decoded before the error.
	return io.ReadAll(io.LimitReader(zr, int64(limit)))
}

// contentText runs a minimal tokenizer over a content stream and returns the
// shown text. Streams without BT are not content streams and give "".
func contentText(data []byte) string {
	if !bytes.Contains(data, []byte("BT")) {
		return ""
	}
	var b strings.Builder
	var operands []string // string operands since the last operator
	inText := false
	inArray := false
	newline := func() {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
	}
	for i := 0; i < len(data); {
		c := data[i]
		switch {
		case c == '%': // comment to end of line
			for i < len(data) && data[i] != '\n' && data[i] != '\r' {
				i++
			}
		case c == '(':
			s, n := pdfLiteral(data[i:])
			operands = append(operands, s)
			i += n
		case c == '<' && i+1 < len(data) && data[i+1] == '<':
			i += 2 // inline dictionary open; contents are tokenized normally
		case c == '<':
			s, n := pdfHex(data[i:])
			operands = append(operands, s)
			i += n
		case c == '[' || c == ']':
			inArray = c == '['
			i++
		case isPDFSpace(c):
			i++
		case isPDFDelim(c):
			i++
		default:
			j := i
			for j < len(data) && !isPDFSpace(data[j]) && !isPDFDelim(data[j]) {
				j++
			}
			tok := string(data[i:j])
			i = j
			switch tok {
			case "BT":
				inText = true
				operands = operands[:0]
			case "ET":
				inText = false
				newline()
				operands = operands[:0]
			case "Tj", "TJ":
				if inText {
					for _, s := range operands {
						b.WriteString(s)
					}
				}
				operands = operands[:0]
			case "'", "\"":
				if inText {
					newline()
					for _, s := range operands {
						b.WriteString(s)
					}
				}
				operands = operands[:0]
			case "Td", "TD", "T*", "Tm":
				if inText {
					newline()
				}
				operands = operands[:0]
			case "BI": // inline image: skip to EI
				if k := bytes.Index(data[i:], []byte("EI")); k >= 0 {
					i += k + 2
				} else {
					i = len(data)
				}
				operands = operands[:0]
			default:
				if len(tok) > 0 && (unicode.IsLetter(rune(tok[0])) || tok[0] == '*') {
					operands = operands[:0] // any other operator
				}
				// A large negative TJ adjustment is a word gap in most generators.
				if inArray && strings.HasPrefix(tok, "-") {
					if v, err := strconv.ParseFloat(tok, 64); err == nil && v <= -200 {
						operands = append(operands, " ")
					}
				}
				// other numbers and names are operands we do not need
			}
		}
	}
	return b.String()
}

func isPDFSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f' || c == 0
}

func isPDFDelim(c byte) bool {
	return strings.IndexByte("()<>[]{}/%", c) >= 0
}

// pdfLiteral decodes a (...) string starting at data[0]; it returns the text
// and the number of bytes consumed.
func pdfLiteral(data []byte) (string, int) {
	var out []byte
	depth := 0
	i := 0
	for i < len(data) {
		c := data[i]
		switch c {
		case '(':
			if depth > 0 {
				out = append(out, c)
			}
			depth++
			i++
		case ')':
			depth--
			i++
			if depth == 0 {
				return decodePDFBytes(out), i
			}
			out = append(out, c)
		case '\\':
			if i+1 >= len(data) {
				i++
				continue
			}
			e := data[i+1]
			i += 2
			switch e {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b', 'f':
			case '\r':
				if i < len(data) && data[i] == '\n' {
					i++
				}
			case '\n':
			default:
				if e >= '0' && e <= '7' {
					v := int(e - '0')
					for k := 0; k < 2 && i < len(data) && data[i] >= '0' && data[i] <= '7'; k++ {
						v = v*8 + int(data[i]-'0')
						i++
					}
					out = append(out, byte(v))
				} else {
					out = append(out, e)
				}
			}
		default:
			out = append(out, c)
			i++
		}
	}
	return decodePDFBytes(out), i
}

// pdfHex decodes a <...> string starting at data[0].
func pdfHex(data []byte) (string, int) {
	end := bytes.IndexByte(data, '>')
	if end < 0 {
		return "", len(data)
	}
	var digits []byte
	for _, c := range data[1:end] {
		if isHex(c) {
			digits = append(digits, c)
		}
	}
	if len(digits)%2 == 1 {
		digits = append(digits, '0')
	}
	out := make([]byte, len(digits)/2)
	for k := range out {
		out[k] = unhex(digits[2*k])<<4 | unhex(digits[2*k+1])
	}
	return decodePDFBytes(out), end + 1
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

// decodePDFBytes maps a string operand to text: UTF-16BE with a BOM is decoded,
// otherwise each byte is taken as Latin-1 (close to WinAnsi/PDFDocEncoding for
// the printable range). Bytes that look like 2-byte glyph ids are dropped by
// plausibleText at the document level.
func decodePDFBytes(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		return decodeUTF16(b[2:], true)
	}
	var sb strings.Builder
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

// plausibleText reports whether extracted text looks like language rather than
// glyph ids: enough letters, and mostly printable characters.
func plausibleText(s string) bool {
	if strings.TrimSpace(s) == "" {
		return false
	}
	var total, printable, letters int
	for _, r := range s {
		if r == utf8.RuneError {
			continue
		}
		total++
		if unicode.IsPrint(r) || r == '\n' || r == '\t' {
			printable++
		}
		if unicode.IsLetter(r) {
			letters++
		}
	}
	if total == 0 {
		return false
	}
	return printable*100 >= total*90 && letters*100 >= total*30
}
