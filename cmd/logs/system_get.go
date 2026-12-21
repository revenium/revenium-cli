package logs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/revenium/revenium-cli/internal/validate"
)

var systemLogDetailTableDef = output.TableDef{
	Headers:      []string{"Field", "Value"},
	StatusColumn: -1,
	KeyValue:     true,
}

// newSystemGetCmd returns `revenium logs system get <log-id>`.
func newSystemGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "get <log-id>",
		Short:       "Get one System log entry in full",
		Annotations: map[string]string{"undocumented": "true"},
		Args:        cobra.ExactArgs(1),
		Long: undocumentedNotice + `

Print one System log entry in full, including its details and suggested
action. The argument is the id in the ID column of revenium logs system list.

Transaction ID and Trace ID are filled only when details holds
transactionId=<id> or traceId=<id> (a colon also works); otherwise they are
blank, never guessed. Reference is the value an entry's details give as
(reference: ...). It is shown as written, in its own row, because the API
does not say what it refers to.

An id this API key cannot read exits 2: it may not exist, or it may belong to
another team. An id the API cannot decode exits 3, as does a response that is
not this entry.

--json prints the entry as the API returns it.`,
		Example: `  # One entry in full
  revenium logs system get NzbXNnn

  # As JSON
  revenium logs system get NzbXNnn --json`,
		RunE: func(c *cobra.Command, args []string) error {
			if err := logArgRefusal(args[0]); err != nil {
				return err
			}
			raw, err := getSystemLogByID(c.Context(), args[0])
			if err != nil {
				if isLogDecodeMiss(err) {
					return noLogMatch(args[0])
				}
				var apiErr *apierrors.APIError
				if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
					return forbiddenLogHint(args[0], err)
				}
				return err
			}
			// Only an object carrying this exact id is this entry; anything
			// else the server answers is reported as no match.
			m, ok := raw.(map[string]interface{})
			if !ok || str(m, "id") != args[0] {
				return noLogMatch(args[0])
			}
			return cmd.Output.Render(systemLogDetailTableDef, systemLogDetailRows(m), m)
		},
	}
}

// getSystemLogByID reads one System log entry by its id. It is kept in its
// own function so the path belongs to the detail call alone. The result is
// left undecoded so any shape the server answers with reaches the echo check.
func getSystemLogByID(ctx context.Context, id string) (interface{}, error) {
	path := fmt.Sprintf("/v2/api/logs/system/internal/%s", url.PathEscape(id))
	var raw interface{}
	if err := cmd.APIClient.Do(ctx, "GET", path, nil, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// logArgRefusal refuses an argument get cannot send. Every refusal costs no
// request. Ids are one URL path segment. In order: a blank argument; one
// holding a control character or bytes that are not valid UTF-8 (refused
// without echoing it, since a terminal would interpret it); and one that
// cannot be one URL path segment: holding /, being . or .. (both resolve to a
// parent path), or failing the resource id rule (?, &, #, %, ../, ..\).
func logArgRefusal(arg string) error {
	if strings.TrimSpace(arg) == "" {
		return &apierrors.ValidationError{Message: "logs system get needs a log id; the argument is blank"}
	}
	if !utf8.ValidString(arg) || strings.IndexFunc(arg, unicode.IsControl) >= 0 {
		return &apierrors.ValidationError{Message: "logs system get needs a log id; " +
			"the argument holds a control character or is not valid UTF-8"}
	}
	if strings.Contains(arg, "/") || arg == "." || arg == ".." || validate.ResourceID(arg) != nil {
		return logShapeRefusal(arg)
	}
	return nil
}

// logShapeRefusal refuses an id that cannot be one URL path segment and names
// where log ids come from.
func logShapeRefusal(arg string) error {
	return &apierrors.ValidationError{Message: fmt.Sprintf(
		"logs system get reads a log id as one URL path segment, so %q cannot be read here. "+
			"Log ids are the ID column of revenium logs system list", arg)}
}

// noLogMatch reports that no System log entry answered for arg. It is a 404
// so the exit code (3) and the --json status agree with a not-found.
func noLogMatch(arg string) error {
	return &apierrors.APIError{
		StatusCode: http.StatusNotFound,
		Message:    fmt.Sprintf("No System log entry matched %q.", arg),
	}
}

// isLogDecodeMiss reports whether err is the 400 the API answers for an id it
// cannot decode, which is its not-found for this route. Every other 400 is a
// bad request. The raw body is read, because the client's message for a 400
// can come from a details field instead of the message text.
func isLogDecodeMiss(err error) bool {
	var apiErr *apierrors.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusBadRequest &&
		strings.Contains(apiErr.Body, "Failed to decode hashed Id")
}

// forbiddenLogHint adds to a 403 that the entry may not exist or may belong to
// another team. The 403 keeps exit 2 and the wrapped error, so the status, the
// request id and any metering-key hint survive. Only the argument is
// interpolated.
func forbiddenLogHint(arg string, err error) error {
	return fmt.Errorf("%w\nThe System log entry %q is not readable with this API key: "+
		"it may not exist, or it may belong to another team.", err, arg)
}

// teamName returns the entry's team label, falling back to its id, or ""
// when the entry carries no team object.
func teamName(m map[string]interface{}) string {
	t, ok := m["team"].(map[string]interface{})
	if !ok {
		return ""
	}
	if l := str(t, "label"); l != "" {
		return l
	}
	return str(t, "id")
}

// systemLogDetailRows returns the key/value rows for one System log entry.
// Each label but Transaction ID, Trace ID and Reference normalises (letters
// and digits, lower-cased) to its response key, so --fields selects the same
// name in a table as under --json; those three are drawn from details and
// select in neither mode. Details is shown whole, never cut. Every server
// string passes through plainText.
func systemLogDetailRows(m map[string]interface{}) [][]string {
	d := str(m, "details")
	return [][]string{
		{"ID", plainText(str(m, "id"))},
		{"Label", plainText(str(m, "label"))},
		{"Created", plainText(output.TimestampVal(m, "created"))},
		{"Updated", plainText(output.TimestampVal(m, "updated"))},
		{"Operation", plainText(str(m, "operation"))},
		{"Status", plainText(str(m, "status"))},
		{"System", plainText(str(m, "system"))},
		{"Provider", plainText(str(m, "provider"))},
		{"Team", plainText(teamName(m))},
		{"Transaction ID", plainText(extractTransactionID(d))},
		{"Trace ID", plainText(extractTraceID(d))},
		{"Reference", plainText(extractReference(d))},
		{"Details", plainText(d)},
		{"Suggested Action", plainText(str(m, "suggestedAction"))},
		{"Resource Type", plainText(str(m, "resourceType"))},
	}
}
