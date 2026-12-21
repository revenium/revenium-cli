package logs

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// nowUTC is the clock the System log window is computed from. Tests replace
// it.
var nowUTC = func() time.Time { return time.Now().UTC() }

// defaultLogWindow is the span used for the bound neither flag gives: the
// last 24 hours with neither flag, or the 24 hours before --to.
const defaultLogWindow = 24 * time.Hour

// detailsCellWidth is the width the Details cell is cut to in the table.
// --json carries details in full.
const detailsCellWidth = 60

// logWindow is the startDate and endDate one `logs system list` sends.
type logWindow struct {
	from, to time.Time
}

// parseLogTime reads one --from or --to value: RFC 3339, or an RFC 3339
// date-time with no zone, which is read as UTC. A date with no time is
// refused. The result is in UTC.
func parseLogTime(name, value string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, value+"Z"); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, &apierrors.ValidationError{
		Message: fmt.Sprintf("--%s %q is not an ISO 8601 date-time (expected e.g. 2026-11-01T00:00:00Z)", name, value),
	}
}

// planLogWindow turns --from and --to into the bounds to send, or refuses a
// window before any request. The API refuses one bound without the other and
// applies a narrow default of its own when given neither, so both bounds are
// always sent: with neither flag the last 24 hours, with --from alone up to
// now, and with --to alone the 24 hours before it. Every bound is cut to whole
// seconds, the precision it is sent at, before the bounds are compared, so a
// window that is empty once sent is refused here. A window whose start is not
// in the past can hold no entry, so it is refused too, whichever flag set the
// start, rather than reported as having no entries.
func planLogWindow(now time.Time, from, to string) (logWindow, error) {
	now = now.UTC().Truncate(time.Second)
	var fromT, toT time.Time
	if from != "" {
		t, err := parseLogTime("from", from)
		if err != nil {
			return logWindow{}, err
		}
		fromT = t.Truncate(time.Second)
	}
	if to != "" {
		t, err := parseLogTime("to", to)
		if err != nil {
			return logWindow{}, err
		}
		toT = t.Truncate(time.Second)
	}

	var w logWindow
	switch {
	case from == "" && to == "":
		w = logWindow{from: now.Add(-defaultLogWindow), to: now}
	case to == "":
		w = logWindow{from: fromT, to: now}
	case from == "":
		w = logWindow{from: toT.Add(-defaultLogWindow), to: toT}
	default:
		if !fromT.Before(toT) {
			return logWindow{}, &apierrors.ValidationError{
				Message: fmt.Sprintf("--from %s is not before --to %s", from, to),
			}
		}
		w = logWindow{from: fromT, to: toT}
	}

	// The window with neither flag starts 24 hours ago, so only a start a
	// flag set can trip this.
	if !w.from.Before(now) {
		if from != "" {
			return logWindow{}, &apierrors.ValidationError{
				Message: fmt.Sprintf("--from %s is in the future", from),
			}
		}
		return logWindow{}, &apierrors.ValidationError{
			Message: fmt.Sprintf("--to %s alone covers the 24 hours from %s, which is in the future",
				to, w.from.Format(time.RFC3339)),
		}
	}
	return w, nil
}

// systemLogTableDef is the System log list table. ID, Created, Operation,
// Status and Details normalise to response keys, so one --fields list selects
// the same columns in the table and under --json. Transaction ID, Trace ID and
// Reference are table-only names drawn from details.
var systemLogTableDef = output.TableDef{
	Headers:      []string{"ID", "Created", "Operation", "Status", "Transaction ID", "Trace ID", "Reference", "Details"},
	StatusColumn: 3,
}

func toSystemLogRows(rows []map[string]interface{}) [][]string {
	out := make([][]string, len(rows))
	for i, m := range rows {
		d := str(m, "details")
		out[i] = []string{
			plainText(str(m, "id")),
			plainText(output.TimestampVal(m, "created")),
			plainText(str(m, "operation")),
			plainText(str(m, "status")),
			plainText(extractTransactionID(d)),
			plainText(extractTraceID(d)),
			plainText(extractReference(d)),
			output.Truncate(plainText(d), detailsCellWidth),
		}
	}
	return out
}

func newSystemListCmd() *cobra.Command {
	var fromFlag, toFlag string
	var status, operation, agent, provider string
	var window logWindow
	c := &cobra.Command{
		Use:         "list",
		Short:       "List System log entries",
		Annotations: map[string]string{"undocumented": "true"},
		Args:        cobra.NoArgs,
		Long: undocumentedNotice + `

Entries are listed newest first. Both ends of the window are always sent. With
neither flag the window is the last 24 hours; --from alone runs to now; --to
alone covers the 24 hours before it. A value with no zone is read as UTC. A
window that starts in the future is refused, because no entry can match it.

Surrounding spaces in a filter value are removed before it is sent.

Transaction ID and Trace ID are filled only when details holds
transactionId=<id> or traceId=<id> (a colon also works); otherwise they are
blank, never guessed. Reference is the value an entry's details give as
(reference: ...). It is shown as written, in its own column, because the API
does not say what it refers to.

--json prints the entries as the API returns them.`,
		Example: `  # Entries from the last 24 hours
  revenium logs system list

  # Entries in a time range
  revenium logs system list --from 2026-09-18T00:00:00Z --to 2026-09-19T00:00:00Z

  # Processing failures in a time range
  revenium logs system list --status FAILURE --from 2026-09-18T00:00:00Z --to 2026-09-19T00:00:00Z

  # Every AI completion processing entry
  revenium logs system list --operation AI_COMPLETION_METRIC_PROCESSING`,
		PreRunE: func(c *cobra.Command, args []string) error {
			// Trimmed once here, so the blank check, the query and the
			// exact operation match all see the same value.
			status = strings.TrimSpace(status)
			operation = strings.TrimSpace(operation)
			agent = strings.TrimSpace(agent)
			provider = strings.TrimSpace(provider)
			filters := []struct{ flag, value string }{
				{"status", status}, {"operation", operation}, {"agent", agent}, {"provider", provider},
			}
			for _, f := range filters {
				if c.Flags().Changed(f.flag) {
					if err := refuseBlank(f.flag, f.value); err != nil {
						return err
					}
				}
			}
			w, err := planLogWindow(nowUTC(), fromFlag, toFlag)
			if err != nil {
				return err
			}
			window = w
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			// The API has no operation parameter and ignores sort, so
			// neither is ever sent.
			q := url.Values{}
			q.Set("startDate", window.from.Format(time.RFC3339))
			q.Set("endDate", window.to.Format(time.RFC3339))
			// The server applies these filters. Rows carry no agent and no
			// provider to check them against, so the CLI does not re-check
			// them; the server names the statuses it accepts when it
			// refuses one.
			if c.Flags().Changed("status") {
				q.Set("status", strings.ToUpper(status))
			}
			if c.Flags().Changed("agent") {
				q.Set("agent", agent)
			}
			if c.Flags().Changed("provider") {
				q.Set("provider", provider)
			}
			// The API has no operation parameter (it ignores one); query
			// searches operations by substring, so it narrows the fetch and
			// keepOperation makes the match exact.
			if c.Flags().Changed("operation") {
				q.Set("query", operation)
			}
			path := "/v2/api/logs/system/internal?" + q.Encode()
			opts := cmd.ListOptsFromFlags(c)
			if c.Flags().Changed("operation") {
				// The exact match must see every page, so an explicit
				// --page or --page-size cannot hide a match.
				opts.FetchAll = true
				opts.Page = -1
				opts.PageSize = -1
			}
			var rows []map[string]interface{}
			if err := cmd.APIClient.DoList(c.Context(), path, opts, &rows); err != nil {
				return err
			}
			rows = dedupeByID(rows)
			if c.Flags().Changed("operation") {
				rows = keepOperation(rows, operation)
			}
			if len(rows) == 0 {
				if cmd.Output.IsJSON() {
					return cmd.Output.RenderJSON([]interface{}{})
				}
				fmt.Fprintln(c.OutOrStdout(), "No System log entries found.")
				return nil
			}
			return cmd.Output.Render(systemLogTableDef, toSystemLogRows(rows), rows)
		},
	}

	c.Flags().StringVar(&fromFlag, "from", "", "Start of the window (ISO 8601, e.g. 2026-11-01T00:00:00Z); defaults to 24 hours before --to, or before now")
	c.Flags().StringVar(&toFlag, "to", "", "End of the window (ISO 8601); defaults to now")
	c.Flags().StringVar(&status, "status", "", "Filter by status, sent to the server upper-cased. The server names the values it accepts when it refuses one (INFO, SUCCESS, WARNING, FAILURE, RETRY as of this release)")
	c.Flags().StringVar(&operation, "operation", "", "Filter to one operation, such as AI_COMPLETION_METRIC_PROCESSING. The server searches operations by substring; the client then keeps only exact matches, ignoring case, and fetches every page to do so")
	c.Flags().StringVar(&agent, "agent", "", "Filter to one agent, matched exactly and case-sensitively by the server. Entries do not show their agent, so the CLI cannot re-check this filter")
	c.Flags().StringVar(&provider, "provider", "", "Filter to one provider, sent to the server. Not yet confirmed against live data: no entry seen so far names a provider")
	cmd.AddListFlags(c)
	return c
}

// refuseBlank refuses a filter flag whose value is empty or only whitespace.
// A blank filter is refused before any request, because the server would
// decide what an empty filter means.
func refuseBlank(flag, value string) error {
	if strings.TrimSpace(value) != "" {
		return nil
	}
	return &apierrors.ValidationError{Message: "--" + flag + " must not be empty"}
}

// keepOperation keeps, in server order, the rows whose operation equals
// operation, ignoring case. The API's search matches any operation containing
// the text, so the exact match runs here.
func keepOperation(rows []map[string]interface{}, operation string) []map[string]interface{} {
	kept := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		if strings.EqualFold(str(r, "operation"), operation) {
			kept = append(kept, r)
		}
	}
	return kept
}

// dedupeByID returns rows in order without any row whose id an earlier row
// already had. Entries arrive newest first, so an entry added while the pages
// are being read pushes later rows down one place and one row can appear on
// two pages; the first occurrence is kept. Ids are compared byte for byte. A
// row with an empty id is always kept, because there is nothing to compare it
// by.
func dedupeByID(rows []map[string]interface{}) []map[string]interface{} {
	seen := make(map[string]bool, len(rows))
	kept := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		id := str(r, "id")
		if id != "" {
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		kept = append(kept, r)
	}
	return kept
}
