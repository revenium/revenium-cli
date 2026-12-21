package metrics

import (
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// nowUTC is the clock the trace window is computed from. Tests replace it.
var nowUTC = func() time.Time { return time.Now().UTC() }

// traceSkewMargin is added to the span back to the window's start, whether
// that start comes from --from or from the default window, before the period
// is chosen. The API counts the period back from its own clock when it serves
// each page. So a client clock running behind the API's, or a slow request or
// a long page walk, would otherwise pick a period that begins after the window
// does, and the window's oldest traces would never be sent. A client-side
// filter can drop rows but cannot restore missing ones. Rows are filtered on
// the client, so the margin only costs download.
const traceSkewMargin = 10 * time.Minute

// defaultTraceWindow is the window used when neither --from nor --to is
// given: the last 24 hours.
const defaultTraceWindow = 24 * time.Hour

// traceWindow is what one `metrics traces` invocation asks for: the period
// sent to the API and the startTime window kept on the client. from is
// inclusive and to exclusive; a zero bound is open. filtered false means no
// startTime filter applies.
type traceWindow struct {
	period   string
	from, to time.Time
	filtered bool
}

// planTraceWindow turns --from and --to into the period to send and the
// window to keep, or refuses a window the API cannot serve. byID marks an id
// lookup: with neither flag it searches the widest period and keeps every
// startTime, because the API applies the id filter only inside the period it
// is given, and a trace older than the default window would otherwise not be
// found.
func planTraceWindow(now time.Time, from, to string, byID bool) (traceWindow, error) {
	var fromT, toT time.Time
	if from != "" {
		t, err := time.Parse(time.RFC3339, from)
		if err != nil {
			return traceWindow{}, &apierrors.ValidationError{
				Message: fmt.Sprintf("--from %q is not an RFC 3339 time (expected e.g. 2026-11-01T00:00:00Z)", from),
			}
		}
		fromT = t
	}
	if to != "" {
		t, err := time.Parse(time.RFC3339, to)
		if err != nil {
			return traceWindow{}, &apierrors.ValidationError{
				Message: fmt.Sprintf("--to %q is not an RFC 3339 time (expected e.g. 2026-11-08T00:00:00Z)", to),
			}
		}
		toT = t
	}

	switch {
	case from == "" && to == "" && byID:
		period, _ := cmd.WidestPeriod()
		return traceWindow{period: period}, nil

	case from == "" && to == "":
		// This is the window an explicit --from of exactly now minus 24
		// hours gives, margin included, so `traces` and that --from give
		// the same answer.
		period, _ := cmd.CoveringPeriod(defaultTraceWindow + traceSkewMargin)
		return traceWindow{period: period, from: now.Add(-defaultTraceWindow), filtered: true}, nil

	case from != "":
		if fromT.After(now) {
			return traceWindow{}, &apierrors.ValidationError{
				Message: fmt.Sprintf("--from %s is in the future", from),
			}
		}
		if to != "" && !fromT.Before(toT) {
			return traceWindow{}, &apierrors.ValidationError{
				Message: fmt.Sprintf("--from %s is not before --to %s", from, to),
			}
		}
		period, ok := cmd.CoveringPeriod(now.Sub(fromT) + traceSkewMargin)
		if !ok {
			return traceWindow{}, &apierrors.ValidationError{
				Message: fmt.Sprintf("metrics traces reaches back at most 365 days, less a 10-minute clock margin (twelve months is the widest period the API serves); --from %s is further back", from),
			}
		}
		return traceWindow{period: period, from: fromT, to: toT, filtered: true}, nil

	default:
		period, reach := cmd.WidestPeriod()
		if !toT.After(now.Add(-reach)) {
			return traceWindow{}, &apierrors.ValidationError{
				Message: fmt.Sprintf("metrics traces reaches back at most 365 days (twelve months, the widest period the API serves); --to %s is further back, so no trace before it can be returned", to),
			}
		}
		return traceWindow{period: period, to: toT, filtered: true}, nil
	}
}

// admits reports whether row started inside w. A row with no readable
// startTime cannot be shown to be inside the window, so it is not admitted.
func (w traceWindow) admits(row map[string]interface{}) bool {
	t, err := time.Parse(time.RFC3339, str(row, "startTime"))
	if err != nil {
		return false
	}
	if !w.from.IsZero() && t.Before(w.from) {
		return false
	}
	if !w.to.IsZero() && !t.Before(w.to) {
		return false
	}
	return true
}

// dedupeByID returns rows in order without any row whose id an earlier row
// already had. The API orders traces newest first, so a trace that arrives
// while the pages are being fetched pushes later rows down one place and one
// row can appear on two pages; the first occurrence is kept. Ids are compared
// byte for byte. A row with an empty id is always kept, because there is
// nothing to compare it by.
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

// keepInWindow returns, in order, the rows w admits.
func keepInWindow(rows []map[string]interface{}, w traceWindow) []map[string]interface{} {
	kept := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		if w.admits(r) {
			kept = append(kept, r)
		}
	}
	return kept
}

// tracesTableDef is the traces list table. Every header but Squad normalises
// to the response key its column shows, as traceDetailRows' labels do, so one
// --fields list selects the same columns in this table, in traces get and
// under --json. Squad shows squadName or squadId and is a table-only name.
var tracesTableDef = output.TableDef{
	Headers:      []string{"ID", "Start Time", "Status", "Models", "Total Tokens", "Error Count", "Total Cost", "Agent", "Squad"},
	StatusColumn: 2,
}

func newTracesCmd() *cobra.Command {
	var squadID, traceID, agent string
	var window traceWindow
	c := &cobra.Command{
		Use:   "traces",
		Short: "Query AI traces",
		Long: `Query AI traces, one row per trace, in the order the API returns them.

The window is --from (inclusive) to --to (exclusive) on each trace's startTime.
With neither flag it is the last 24 hours.

The API takes only a period, counted back from its own clock. The command
sends the smallest period that covers the window's start plus a 10-minute
margin, so a client clock behind the API's, or a slow request, cannot leave
the oldest traces out. It fetches every page and keeps only the traces that
started inside the window. For the default 24 hours that period is seven days.
With only --to it keeps the traces that started before --to, back to twelve
months before now, the widest period the API serves. A --from more than
365 days back, less the 10-minute margin, is refused.

--trace-id asks the API for one trace by its exact id, and searches the last
twelve months unless --from or --to is given.

To read one trace in full, with no time limit, run:
  revenium metrics traces get <traceId>

--page and --page-size are accepted, but every page of the period is fetched,
so no trace in the window is missed.`,
		Args: cobra.NoArgs,
		Example: `  # Traces that started in the last 24 hours
  revenium metrics traces

  # Traces that started in a time range (the start is included, the end is not)
  revenium metrics traces --from 2026-11-01T00:00:00Z --to 2026-11-08T00:00:00Z

  # Find one trace by its id (searches the last twelve months)
  revenium metrics traces --trace-id 20261002_021228_a0bfe9

  # Traces from one agent (client-side)
  revenium metrics traces --agent Hermes

  # Filter to a single squad (client-side)
  revenium metrics traces --squad-id squad-loan-proc-12345`,
		PreRunE: func(c *cobra.Command, args []string) error {
			// A blank id is refused before any request: with no window it
			// would search the widest period under a filter whose meaning
			// the server alone decides.
			if c.Flags().Changed("trace-id") {
				if err := refuseBlank("trace-id", traceID); err != nil {
					return err
				}
			}
			if c.Flags().Changed("agent") {
				if err := refuseBlank("agent", agent); err != nil {
					return err
				}
			}
			w, err := planTraceWindow(nowUTC(), fromFlag, toFlag, c.Flags().Changed("trace-id"))
			if err != nil {
				return err
			}
			window = w
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			q := url.Values{}
			q.Set("period", window.period)
			if c.Flags().Changed("trace-id") {
				q.Set("traceId", traceID)
			}
			path := "/v2/api/sources/metrics/ai/traces?" + q.Encode()
			opts := cmd.ListOptsFromFlags(c)
			// The window filter must see every page of the period, so an
			// explicit --page or --page-size cannot narrow the fetch.
			opts.FetchAll = true
			opts.Page = -1
			opts.PageSize = -1
			var rows []map[string]interface{}
			if err := cmd.APIClient.DoList(c.Context(), path, opts, &rows); err != nil {
				return err
			}
			rows = dedupeByID(rows)
			if window.filtered {
				rows = keepInWindow(rows, window)
			}
			if c.Flags().Changed("trace-id") {
				// Rows carry the trace id in `id`. The server already
				// filtered on it; the re-check means a host that ignores or
				// loosens the filter cannot turn other traces into a match.
				rows = keepExactID(rows, "id", traceID)
			}
			if c.Flags().Changed("agent") {
				// The API ignores an agent parameter on this endpoint, so
				// the agent is never sent and the exact match runs here,
				// over every page.
				rows = keepExactID(rows, "agent", agent)
			}
			if c.Flags().Changed("squad-id") {
				// Client-side exact match: no server-side squad filter
				// exists on this endpoint.
				rows = filterBySquadID(rows, squadID)
			}
			if len(rows) == 0 {
				if cmd.Output.IsJSON() {
					return cmd.Output.RenderJSON([]interface{}{})
				}
				fmt.Fprintln(c.OutOrStdout(), "No traces found.")
				return nil
			}
			return cmd.Output.Render(tracesTableDef, toTracesRows(rows), rows)
		},
	}

	c.Flags().StringVar(&agent, "agent", "", "Filter to a single agent (client-side, exact match on agent — the server ignores an agent parameter on this endpoint)")
	c.Flags().StringVar(&squadID, "squad-id", "", "Filter to a single squad (client-side, exact match on squadId — no server-side squad filter exists on this endpoint)")
	c.Flags().StringVar(&traceID, "trace-id", "", "Find one trace by its exact id, the ID column (server-side). Without --from/--to, searches the last twelve months instead of the last 24 hours")
	cmd.AddListFlags(c)
	c.AddCommand(newTracesGetCmd())
	return c
}

// plainText returns s without any control character (C0, tab and newline
// included, DEL and C1) and without any Unicode format character (category
// Cf: bidi overrides and isolates, zero-width characters, the byte-order mark,
// the soft hyphen). Trace fields come from the server and are printed into a
// terminal, so a value cannot carry an escape sequence into it, nor visually
// reorder or hide part of a cell. A zero-width joiner is Cf too, so an emoji
// joined sequence shows as its parts. The --json output keeps the server's
// text unchanged.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

func toTracesRows(rows []map[string]interface{}) [][]string {
	out := make([][]string, len(rows))
	for i, m := range rows {
		out[i] = []string{
			plainText(str(m, "id")),
			plainText(output.TimestampVal(m, "startTime")),
			plainText(str(m, "status")),
			plainText(joinStrList(m, "models")),
			formatNumber(floatVal(m, "totalTokens")),
			formatNumber(floatVal(m, "errorCount")),
			formatCost(floatVal(m, "totalCost")),
			plainText(str(m, "agent")),
			plainText(squadCell(m)),
		}
	}
	return out
}
