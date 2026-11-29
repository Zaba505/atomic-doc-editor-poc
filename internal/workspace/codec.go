package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"
)

// ErrNotText is a file that is not valid UTF-8 or holds a NUL byte, so the
// editor will not open it (design §4.4 step 2).
var ErrNotText = errors.New("workspace: binary or not UTF-8; not editable")

// EOL is the line ending a file is written back with.
type EOL int

// The line endings an editable file can have. The zero value is LF.
const (
	LF EOL = iota
	CRLF
)

// mixedLineEndings is Document.ReadOnly for a file the textarea cannot
// round-trip (D10).
const mixedLineEndings = "mixed line endings"

// utf8BOM is the UTF-8 byte order mark.
const utf8BOM = "\xEF\xBB\xBF"

// Document is one file as the editor shows it.
type Document struct {
	Path     Path
	Text     string // LF-normalised, BOM removed
	EOL      EOL
	BOM      bool
	Base     string // lower-case hex SHA-256 of the bytes on disk
	Size     int64
	ReadOnly string // "" when editable, otherwise the reason (mixed line endings)
}

// Decode turns a file's bytes into a Document, following design §4.4 steps 2
// to 6. raw that is not valid UTF-8, or that holds a NUL byte, is ErrNotText.
//
// A leading UTF-8 BOM is removed and recorded in BOM; a BOM later in the file
// stays in Text as U+FEFF. Line endings are counted after the BOM: only "\n",
// or none, is LF; only "\r\n" is CRLF; anything else, a mix or any lone "\r",
// sets ReadOnly to "mixed line endings" and leaves EOL as LF. Text has each
// "\r\n" turned into "\n". Base and Size describe the whole of raw, BOM
// included. Path is left zero for the caller to fill in.
func Decode(raw []byte) (Document, error) {
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return Document{}, ErrNotText
	}
	sum := sha256.Sum256(raw)
	d := Document{
		Base: hex.EncodeToString(sum[:]),
		Size: int64(len(raw)),
	}

	content := string(raw)
	if rest, ok := strings.CutPrefix(content, utf8BOM); ok {
		d.BOM = true
		content = rest
	}

	var lf, crlf, cr int
	for i := 0; i < len(content); i++ {
		switch content[i] {
		case '\n':
			lf++
		case '\r':
			if i+1 < len(content) && content[i+1] == '\n' {
				crlf++
				i++
			} else {
				cr++
			}
		}
	}
	switch {
	case cr == 0 && crlf == 0:
		d.EOL = LF
	case cr == 0 && lf == 0:
		d.EOL = CRLF
	default:
		d.EOL = LF
		d.ReadOnly = mixedLineEndings
	}

	d.Text = strings.ReplaceAll(content, "\r\n", "\n")
	return d, nil
}

// Encode turns LF text into a file's bytes: each "\n" becomes "\r\n" when eol
// is CRLF, and any other eol writes LF; a BOM is prefixed when bom is set.
// Encode does not normalise text; callers pass LF text, such as the output of
// NormalizeNewlines.
func Encode(text string, eol EOL, bom bool) []byte {
	if eol == CRLF {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if !bom {
		return []byte(text)
	}
	out := make([]byte, 0, len(utf8BOM)+len(text))
	out = append(out, utf8BOM...)
	return append(out, text...)
}

// NormalizeNewlines turns each "\r\n" in text into "\n", then each remaining
// "\r" into "\n", so its result never holds a "\r" (design §4.5 step 4).
// Browsers submit textarea line breaks as CRLF.
func NormalizeNewlines(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}
