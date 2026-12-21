package logs

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// txRE and traceRE accept only an explicit `transactionId=` or
// `transactionId:` token (`traceId` for traceRE), optionally followed by one
// space and one opening quote or bracket, and not preceded by a letter, digit
// or underscore, so `parent_traceId=` names another id, not this entry's. The
// literal is case-sensitive. Each pattern always matches at the first such
// token, so the first token decides and a later token never fills the column.
// The id ends at whitespace, a comma, a semicolon, a colon, a quote or a
// bracket, or at the end of the text; a dot does not end it, because an id may
// hold one. extractToken leaves the column blank for an empty id, an id
// holding a control or format character, or an id longer than 255
// characters, rather than showing a value cut short or disguised. Go's regexp
// has no lookbehind, so `(?:^|[^A-Za-z0-9_])` stands in for one.
var (
	txRE    = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])transactionId[=:] ?["'(\[]?([^\s,;:"'()\[\]]*)`)
	traceRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])traceId[=:] ?["'(\[]?([^\s,;:"'()\[\]]*)`)
)

// refRE reads the value an entry gives as `(reference: X)`. That value is
// never written into the transaction id column, because the API does not say
// what it refers to.
var refRE = regexp.MustCompile(`\(reference: ([^\s()]+)\)`)

// idTrailing is the punctuation trimmed from the end of an extracted id, so a
// sentence's full stop or a closing bracket is not taken as part of it.
const idTrailing = ".)]}'\""

// extractTransactionID returns the id an entry's details give as
// transactionId=<id> or transactionId:<id>, with trailing punctuation
// trimmed, or "" when details carries no such token. Nothing else is ever
// taken for a transaction id.
func extractTransactionID(details string) string {
	return extractToken(txRE, details)
}

// extractTraceID returns the id an entry's details give as traceId=<id> or
// traceId:<id>, with trailing punctuation trimmed, or "" when details carries
// no such token.
func extractTraceID(details string) string {
	return extractToken(traceRE, details)
}

// extractReference returns the value inside an entry's `(reference: X)`, or
// "" when details carries none. It is shown in its own column only.
func extractReference(details string) string {
	m := refRE.FindStringSubmatch(details)
	if m == nil {
		return ""
	}
	return m[1]
}

// extractToken returns the first id re captures in details, with trailing
// punctuation trimmed, or "" when there is none, it is empty, it holds a
// control or format character, or it is longer than 255 characters. The
// first token decides: a later token never replaces a blank first id.
func extractToken(re *regexp.Regexp, details string) string {
	m := re.FindStringSubmatch(details)
	if m == nil {
		return ""
	}
	id := strings.TrimRight(m[1], idTrailing)
	if id == "" || utf8.RuneCountInString(id) > 255 ||
		strings.IndexFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return ""
	}
	return id
}
