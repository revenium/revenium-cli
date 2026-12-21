package metrics

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/revenium/revenium-cli/internal/validate"
)

var traceDetailTableDef = output.TableDef{
	Headers:      []string{"Field", "Value"},
	StatusColumn: -1,
	KeyValue:     true,
}

// newTracesGetCmd returns `revenium metrics traces get <traceId>`.
//
// The argument is sent as one path segment of the detail endpoint, which is
// not bounded by a period. Arguments that cannot be sent as one segment are
// refused before any request, with the list's --trace-id filter named as the
// route that still finds them.
func newTracesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <traceId>",
		Short: "Get one AI trace in full by its id",
		Long: `Print one AI trace in full: every field the API returns for it.

The argument is the id in the ID column of "revenium metrics traces".
get has no time limit, while the list reaches back at most twelve months.

An id that is . or .., or that holds /, ?, &, #, %, ../ or ..\, cannot be
read as one URL path segment, so get refuses it. Use
"revenium metrics traces --trace-id <id>" instead.

--from and --to are refused: get reads one trace by its id. A response that
is not this trace exits 3, as a not-found does.`,
		Args: cobra.ExactArgs(1),
		Example: `  # One trace in full
  revenium metrics traces get 20261002_021228_a0bfe9

  # As JSON
  revenium metrics traces get 20261002_021228_a0bfe9 --json`,
		RunE: func(c *cobra.Command, args []string) error {
			if err := traceArgRefusal(args[0]); err != nil {
				return err
			}
			if fromFlag != "" || toFlag != "" {
				return traceGetWindowRefusal()
			}
			raw, err := getTraceByID(c.Context(), args[0])
			if err != nil {
				return err
			}
			// Sibling routes under the same parent path answer 200 with
			// other data (an aggregate object, an array), so only an object
			// carrying this exact id is this trace.
			m, ok := raw.(map[string]interface{})
			if !ok || str(m, "id") != args[0] {
				return noTraceMatch(args[0])
			}
			return cmd.Output.Render(traceDetailTableDef, traceDetailRows(m), m)
		},
	}
}

// getTraceByID reads one trace by its id. It is kept in its own function so
// the path belongs to the detail call alone. The result is left undecoded
// because a sibling route under the same parent can answer with an array.
func getTraceByID(ctx context.Context, id string) (interface{}, error) {
	path := fmt.Sprintf("/v2/api/sources/metrics/ai/traces/%s", url.PathEscape(id))
	var raw interface{}
	if err := cmd.APIClient.Do(ctx, "GET", path, nil, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// traceArgRefusal refuses an argument get cannot send. Every refusal costs no
// request. In order: a blank argument; one holding a control character or
// bytes that are not valid UTF-8 (refused without echoing it, since a
// terminal would interpret it); and one that cannot be one URL path segment:
// holding /, being . or .. (both resolve to a parent path), or failing the
// resource id rule (?, &, #, %, ../, ..\). A shape refusal names the list's
// --trace-id filter, which carries any id as a query value.
func traceArgRefusal(arg string) error {
	if strings.TrimSpace(arg) == "" {
		return &apierrors.ValidationError{Message: "traces get needs a trace id; the argument is blank"}
	}
	if !utf8.ValidString(arg) || strings.IndexFunc(arg, unicode.IsControl) >= 0 {
		return &apierrors.ValidationError{Message: "traces get needs a trace id; " +
			"the argument holds a control character or is not valid UTF-8"}
	}
	if strings.Contains(arg, "/") || arg == "." || arg == ".." || validate.ResourceID(arg) != nil {
		return traceShapeRefusal(arg)
	}
	return nil
}

// traceShapeRefusal refuses an id that cannot be one URL path segment and
// names the route that still finds it.
func traceShapeRefusal(arg string) error {
	return &apierrors.ValidationError{Message: fmt.Sprintf(
		"traces get reads a trace id as one URL path segment, so %s cannot be read here. "+
			"Find it with: revenium metrics traces --trace-id %s", shellQuote(arg), shellQuote(arg))}
}

// traceGetWindowRefusal refuses --from or --to on get. The detail endpoint
// takes no window.
func traceGetWindowRefusal() error {
	return &apierrors.ValidationError{Message: "traces get reads one trace by its id and takes no --from or --to. " +
		"To find a trace inside a window, run: revenium metrics traces --trace-id <id> --from <start> --to <end>"}
}

// noTraceMatch reports that no trace answered for arg. It is a 404 so the exit
// code (3) and the --json status agree with a not-found.
func noTraceMatch(arg string) error {
	return &apierrors.APIError{
		StatusCode: http.StatusNotFound,
		Message:    fmt.Sprintf("No trace matched %q.", arg),
	}
}

// joinTopShares renders a ranked share list such as topModelsByCost as
// "name (P%)" entries joined with ", ". Elements that are not objects are
// skipped; an absent key or a value that is not an array gives "".
func joinTopShares(m map[string]interface{}, key string) string {
	raw, ok := m[key].([]interface{})
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(raw))
	for _, v := range raw {
		el, ok := v.(map[string]interface{})
		if !ok {
			continue
		}
		pct := strconv.FormatFloat(floatVal(el, "percentage"), 'f', -1, 64)
		parts = append(parts, fmt.Sprintf("%s (%s%%)", str(el, "name"), pct))
	}
	return strings.Join(parts, ", ")
}

// traceDetailRows returns the key/value rows for one trace. Each label
// normalises (letters and digits, lower-cased) to its response key, so
// --fields selects the same name in a table as under --json. Every server
// string passes through plainText.
func traceDetailRows(m map[string]interface{}) [][]string {
	return [][]string{
		{"ID", plainText(str(m, "id"))},
		{"Label", plainText(str(m, "label"))},
		{"Trace Name", plainText(str(m, "traceName"))},
		{"Status", plainText(str(m, "status"))},
		{"Start Time", plainText(output.TimestampVal(m, "startTime"))},
		{"End Time", plainText(output.TimestampVal(m, "endTime"))},
		{"Trace Duration", formatDuration(floatVal(m, "traceDuration"))},
		{"Total Duration Sum", formatDuration(floatVal(m, "totalDurationSum"))},
		{"Time To First Token", formatDuration(floatVal(m, "timeToFirstToken"))},
		{"Agent", plainText(str(m, "agent"))},
		{"Squad ID", plainText(str(m, "squadId"))},
		{"Environment", plainText(str(m, "environment"))},
		{"Models", plainText(joinStrList(m, "models"))},
		{"Providers", plainText(joinStrList(m, "providers"))},
		{"Trace Types", plainText(joinStrList(m, "traceTypes"))},
		{"Operation Types", plainText(joinStrList(m, "operationTypes"))},
		{"Task Types", plainText(joinStrList(m, "taskTypes"))},
		{"Transaction Count", formatNumber(floatVal(m, "transactionCount"))},
		{"Error Count", formatNumber(floatVal(m, "errorCount"))},
		{"Input Tokens", formatNumber(floatVal(m, "inputTokens"))},
		{"Output Tokens", formatNumber(floatVal(m, "outputTokens"))},
		{"Total Tokens", formatNumber(floatVal(m, "totalTokens"))},
		{"Total Cost", formatCost(floatVal(m, "totalCost"))},
		{"Organization Name", plainText(str(m, "organizationName"))},
		{"Product Name", plainText(str(m, "productName"))},
		{"Subscriber Email", plainText(str(m, "subscriberEmail"))},
		{"Top Models By Cost", plainText(joinTopShares(m, "topModelsByCost"))},
		{"Top Providers By Cost", plainText(joinTopShares(m, "topProvidersByCost"))},
		{"Top Task Types By Duration", plainText(joinTopShares(m, "topTaskTypesByDuration"))},
		{"Resource Type", plainText(str(m, "resourceType"))},
		{"Created", plainText(output.TimestampVal(m, "created"))},
		{"Updated", plainText(output.TimestampVal(m, "updated"))},
	}
}
