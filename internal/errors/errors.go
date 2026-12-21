// Package errors provides styled error rendering and API error types.
package errors

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
)

// MaxVerboseBodyBytes is the most response-body bytes VerboseError prints.
const MaxVerboseBodyBytes = 4096

const (
	// maxHeaderValueBytes caps each diagnostic header value.
	maxHeaderValueBytes = 128
	// minSecretLen is the shortest secret masked by exact match, so short
	// test keys never garble ordinary bodies.
	minSecretLen = 8
)

// DiagnosticHeader is one allowlisted response header kept for diagnostics.
type DiagnosticHeader struct {
	Name  string
	Value string
}

// APIError represents an error response from the Revenium API.
type APIError struct {
	StatusCode int
	Message    string
	Body       string
	// DiagnosticHeaders holds the allowlisted diagnostic response headers that
	// were present, in display order.
	DiagnosticHeaders []DiagnosticHeader
}

// Error implements the error interface, returning the error message.
func (e *APIError) Error() string {
	return e.Message
}

// VerboseError returns the -v diagnostic block: one `< name: value` line per
// diagnostic header, then a `< Body: ...` line, with every value masked
// (exact secrets plus credential shapes), stripped of control runes and
// truncated. It never includes Message or StatusCode.
func (e *APIError) VerboseError(secrets ...string) string {
	var b strings.Builder
	for _, h := range e.DiagnosticHeaders {
		b.WriteString("< ")
		b.WriteString(SanitizeHeaderValue(h.Name))
		b.WriteString(": ")
		b.WriteString(SanitizeHeaderValue(maskSecrets(h.Value, secrets...)))
		b.WriteString("\n")
	}
	if e.Body == "" {
		b.WriteString("< Body: (empty)\n")
	} else {
		b.WriteString("< Body: ")
		b.WriteString(SanitizeBody(e.Body, secrets...))
		b.WriteString("\n")
	}
	return b.String()
}

// Credential-shape patterns, applied in this order after exact-secret masking.
var (
	meteringKeyPattern = regexp.MustCompile(`rev_mk_[A-Za-z0-9_-]+`)
	skKeyPattern       = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	bearerPattern      = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]+`)
	keyValuePattern    = regexp.MustCompile(`(?i)("?(?:x-api-key|api[_-]?key|apikey|authorization|password|secret|token)"?\s*[:=]\s*"?)[^"\s,}]+`)
)

// maskSecrets replaces each exact secret of at least minSecretLen bytes with
// `****` plus its last four bytes, then masks credential-shaped values.
func maskSecrets(s string, secrets ...string) string {
	for _, secret := range secrets {
		if len(secret) < minSecretLen {
			continue
		}
		s = strings.ReplaceAll(s, secret, "****"+secret[len(secret)-4:])
	}
	s = meteringKeyPattern.ReplaceAllString(s, "rev_mk_****")
	s = skKeyPattern.ReplaceAllString(s, "sk-****")
	s = bearerPattern.ReplaceAllString(s, "Bearer ****")
	s = keyValuePattern.ReplaceAllString(s, "${1}****")
	return s
}

// isControl reports whether r is a C0 control, DEL or a C1 control.
func isControl(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f)
}

// truncateRunes cuts s to at most limit bytes on a rune boundary.
func truncateRunes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	i := limit
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// SanitizeBody makes a response body safe to print: it masks secrets and
// credential shapes, drops control runes other than newline and tab, and
// truncates to MaxVerboseBodyBytes with a note giving the raw length. The
// order (mask, strip, truncate) is load-bearing.
func SanitizeBody(body string, secrets ...string) string {
	if body == "" {
		return ""
	}
	s := maskSecrets(body, secrets...)
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if isControl(r) {
			return -1
		}
		return r
	}, s)
	if len(s) > MaxVerboseBodyBytes {
		s = truncateRunes(s, MaxVerboseBodyBytes) + fmt.Sprintf(" … (truncated, %d bytes)", len(body))
	}
	return s
}

// SanitizeHeaderValue drops every control rune, newline and tab included,
// and caps the value at 128 bytes on a rune boundary.
func SanitizeHeaderValue(v string) string {
	v = strings.Map(func(r rune) rune {
		if isControl(r) {
			return -1
		}
		return r
	}, v)
	return truncateRunes(v, maxHeaderValueBytes)
}

// RenderError returns the message wrapped in a Lip Gloss styled error box
// with a red rounded border.
func RenderError(msg string) string {
	style := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("196")).
		Foreground(lipgloss.Color("196")).
		Padding(0, 1)

	return style.Render("Error: " + msg)
}
