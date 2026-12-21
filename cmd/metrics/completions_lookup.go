package metrics

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/revenium/revenium-cli/internal/validate"
)

// maxCandidates bounds how many matching records a refusal lists. Past it the
// refusal says how many more matched, so a cut list never reads as complete.
const maxCandidates = 20

// completionAmbiguity refuses a get whose transactionId matched several
// records. Each candidate is listed in the order the server returned it, with
// its hashed id, requestTime, model, provider and cost, so the caller can
// choose one. Every server-supplied cell is sanitised because the message is
// printed to a terminal. The candidates live only in the message text: the
// error is a plain ValidationError (exit 4).
func completionAmbiguity(txID string, rows []map[string]interface{}) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%d completions share transactionId %q, so get will not pick one:\n", len(rows), txID)
	for i, r := range rows {
		if i == maxCandidates {
			// ASCII on purpose: the message may reach a terminal that
			// cannot render an ellipsis character.
			fmt.Fprintf(&b, "  and %d more\n", len(rows)-maxCandidates)
			break
		}
		fmt.Fprintf(&b, "  %s  %s  %s  %s  %s\n",
			apierrors.SanitizeHeaderValue(str(r, "id")),
			apierrors.SanitizeHeaderValue(output.TimestampVal(r, "requestTime")),
			apierrors.SanitizeHeaderValue(str(r, "model")),
			apierrors.SanitizeHeaderValue(str(r, "provider")),
			formatCost(floatVal(r, "totalCost")))
	}
	fmt.Fprintf(&b, "Run \"revenium metrics completions get <hashed-id>\" with an id above for one record, "+
		"or \"revenium metrics completions --transaction-id %s --json\" for all of them as data.", shellQuote(txID))
	return &apierrors.ValidationError{Message: b.String()}
}

// shellQuote returns s as one word for a POSIX shell (sh, bash, zsh), so a
// suggested command can be pasted as printed. A value made only of ASCII
// letters, digits and -._:/@+, is returned as is; any other value is
// single-quoted, with each single quote inside it closed, escaped with a
// backslash and reopened. The safe set leaves out =, ~ and % because some
// shells expand a word that starts with them.
func shellQuote(s string) string {
	safe := s != ""
	for i := 0; i < len(s) && safe; i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("-._:/@+,", c) >= 0:
		default:
			safe = false
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// eventUUIDPattern matches a canonical 8-4-4-4-12 UUID in either case, with no
// braces, prefix or surrounding space.
var eventUUIDPattern = regexp.MustCompile(`^(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// isEventUUID reports whether s has the shape of the event id a metering send
// returns. Stored completions are never addressed by that id.
func isEventUUID(s string) bool {
	return eventUUIDPattern.MatchString(s)
}

// eventUUIDRefusal refuses a UUID argument and names the list form, which
// still finds a completion whose transactionId happens to be a UUID.
func eventUUIDRefusal(arg string) error {
	return &apierrors.ValidationError{Message: "get does not accept a UUID: that is the event id a metering send " +
		"returns (HTTP 201), not the id of a stored completion. If this UUID is the transactionId you sent, run: " +
		"revenium metrics completions --transaction-id " + shellQuote(arg)}
}

// windowRefusal refuses --from or --to on get. get counts every record with
// the transactionId, so a window would make that count partial.
func windowRefusal() error {
	return &apierrors.ValidationError{Message: "get searches all time and does not take --from or --to. " +
		"To narrow by time, run: revenium metrics completions --transaction-id <id> --from <start> --to <end>"}
}

// blankIDRefusal refuses an argument that is empty or only whitespace.
func blankIDRefusal(arg string) error {
	if strings.TrimSpace(arg) != "" {
		return nil
	}
	return &apierrors.ValidationError{Message: "get needs a transactionId or a hashed id; the argument is blank"}
}

// controlIDRefusal refuses an argument holding a control character (C0, DEL
// or C1) or bytes that are not valid UTF-8. The argument is echoed in
// refusals and suggested commands, so a value a terminal would interpret is
// refused before any request. The message does not include the argument.
func controlIDRefusal(arg string) error {
	bad := !utf8.ValidString(arg)
	for _, r := range arg {
		if unicode.IsControl(r) {
			bad = true
			break
		}
	}
	if !bad {
		return nil
	}
	return &apierrors.ValidationError{Message: "get needs a transactionId or a hashed id; " +
		"the argument holds a control character or is not valid UTF-8"}
}

// reservedCompletionSegments holds the API's literal routes beside the hashed
// id under the completions path (reference-data, export) and the dot segments
// a proxy would resolve to a parent path. None of them can be a hashed id, and
// sending one to the hashed-id path reads other data, not a completion.
var reservedCompletionSegments = map[string]bool{
	".":              true,
	"..":             true,
	"reference-data": true,
	"export":         true,
}

// canBeHashedID reports whether arg can be a hashed id. A hashed id is a
// single path segment, and an argument holding ?, &, #, %, ../ or ..\ cannot
// be one. Neither can an argument that is exactly ., .., reference-data or
// export (matched byte for byte, case-sensitive). Such an argument is never
// sent to the hashed-id path.
func canBeHashedID(arg string) bool {
	return validate.ResourceID(arg) == nil && !reservedCompletionSegments[arg]
}

// isHashedIDMiss reports whether the hashed-id GET said the argument names no
// record: a 404, or the 400 the API answers for a value it cannot decode as a
// hashed id. Every other failure is a failed request, not a miss.
func isHashedIDMiss(err error) bool {
	var apiErr *apierrors.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusBadRequest
}

// keepExactID keeps, in server order, the rows whose key is exactly value,
// byte for byte. Ids are opaque, so there is no case folding and no trimming.
// The server already filters on the id; the check means a host that ignores
// or loosens the filter cannot turn other records into a match or a refusal.
func keepExactID(rows []map[string]interface{}, key, value string) []map[string]interface{} {
	kept := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		if str(r, key) == value {
			kept = append(kept, r)
		}
	}
	return kept
}

// noCompletionMatch reports that arg matched no completion either way. It is
// a 404 so the exit code (3) and the --json status agree with a not-found.
func noCompletionMatch(arg string) error {
	return &apierrors.APIError{
		StatusCode: http.StatusNotFound,
		Message:    fmt.Sprintf("No completion matched %q as a transactionId or a hashed id.", arg),
	}
}
