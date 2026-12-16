// Package redact strips secrets from error text before it is logged or shown.
// gotohp includes Google's response body in some errors; credentials, tokens and
// upload session IDs must never reach gphotos.db's logs table or the console.
package redact

import (
	"regexp"
	"strings"
)

// MaxLen caps logged error text (Google sometimes answers with a whole HTML page).
const MaxLen = 300

var patterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`), `Bearer [redacted]`},
	// key=value pairs of credentials and auth responses (Token=, Auth=, oauth_token=, ...)
	{regexp.MustCompile(`(?i)\b(token|auth|oauth_token|masterToken|EncryptedPasswd|client_sig|androidId|upload_id|Authorization|SID|LSID)(\s*[=:]\s*)("?)[^\s&"',;]+`), `$1$2$3[redacted]`},
	// Google token formats
	{regexp.MustCompile(`\b(ya29\.|aas_et/|oauth2_4/|1//)[A-Za-z0-9._~+/=-]+`), `[redacted]`},
}

// String returns s with secrets replaced and its length capped.
func String(s string) string {
	for _, p := range patterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > MaxLen {
		s = string(r[:MaxLen]) + "..."
	}
	return s
}

// Error is String(err.Error()), or "" for nil.
func Error(err error) string {
	if err == nil {
		return ""
	}
	return String(err.Error())
}
