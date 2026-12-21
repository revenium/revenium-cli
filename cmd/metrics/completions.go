package metrics

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

var completionsTableDef = output.TableDef{
	Headers:      []string{"ID", "Model", "Input", "Output", "Cached", "Reasoning", "TTFT", "Tok/Min", "Duration", "Stop Reason", "Cost", "Organization", "Agent", "Subscriber", "Squad"},
	StatusColumn: -1,
}

// promptsTableDef and referenceDataTableDef render single-object responses
// as 2-column key/value tables (mirrors cmd/jobs/roi.go's renderROI pattern)
// since GET .../completions/{id}/prompts and .../completions/reference-data
// both return a single flat object (PromptDataResource /
// AICompletionMetricReferenceData per the live platform spec), not a list —
// deviates from 04-05-PLAN.md's "prompts is likely a list (DoList)"
// assumption, which the live spec disproves (Rule 1: fix to match the
// verified source of truth).
var promptsTableDef = output.TableDef{
	Headers:      []string{"Field", "Value"},
	StatusColumn: -1,
	KeyValue:     true,
}

var referenceDataTableDef = output.TableDef{
	Headers:      []string{"Field", "Value"},
	StatusColumn: -1,
	KeyValue:     true,
}

func newCompletionsCmd() *cobra.Command {
	var squadID string
	var transactionID string
	var traceID string
	c := &cobra.Command{
		Use:   "completions",
		Short: "Query AI completion metrics",
		Args:  cobra.NoArgs,
		Example: `  # Query completion metrics for last 24 hours
  revenium metrics completions

  # Query with time range
  revenium metrics completions --from 2024-01-01T00:00:00Z --to 2024-01-31T23:59:59Z

  # Filter to a single squad (client-side)
  revenium metrics completions --squad-id squad-loan-proc-12345

  # Find completions by the transactionId you sent (searches all time unless --from/--to is given)
  revenium metrics completions --transaction-id txn-abc123

  # Find the completions in one trace
  revenium metrics completions --trace-id trace-abc123`,
		RunE: func(c *cobra.Command, args []string) error {
			// A blank id is refused before any request: with no window
			// it would ask for the team's whole history under a filter
			// whose meaning the server alone decides.
			for _, f := range []struct{ name, value string }{
				{"transaction-id", transactionID},
				{"trace-id", traceID},
			} {
				if c.Flags().Changed(f.name) {
					if err := refuseBlank(f.name, f.value); err != nil {
						return err
					}
				}
			}
			// An id filter is applied by the server, and the rows it
			// returns are checked here for the exact id. It drops the 24h
			// default window: a record found by the id the sender
			// already holds can be older than a day.
			ids := url.Values{}
			if c.Flags().Changed("transaction-id") {
				ids.Set("transactionId", transactionID)
			}
			if c.Flags().Changed("trace-id") {
				ids.Set("traceId", traceID)
			}
			var pathOpts []pathOption
			if len(ids) > 0 {
				pathOpts = append(pathOpts, omitDefaultWindow)
			}
			var metrics []map[string]interface{}
			path := buildPath("/v2/api/sources/metrics/ai/completions", pathOpts...)
			if len(ids) > 0 {
				if strings.Contains(path, "?") {
					path += "&" + ids.Encode()
				} else {
					path += "?" + ids.Encode()
				}
			}
			opts := cmd.ListOptsFromFlags(c)
			if c.Flags().Changed("squad-id") {
				// D-10/Pitfall 5: force a full-pageset fetch so a match on a
				// later page isn't missed. FetchAll alone is not enough —
				// api.Client.DoList only fetches all pages when neither Page
				// nor PageSize is explicitly set, so any explicit --page/
				// --page-size must also be cleared here.
				opts.FetchAll = true
				opts.Page = -1
				opts.PageSize = -1
			}
			if err := cmd.APIClient.DoList(c.Context(), path, opts, &metrics); err != nil {
				return err
			}
			if c.Flags().Changed("transaction-id") {
				metrics = keepExactID(metrics, "transactionId", transactionID)
			}
			if c.Flags().Changed("trace-id") {
				metrics = keepExactID(metrics, "traceId", traceID)
			}
			if c.Flags().Changed("squad-id") {
				// Client-side exact-match filter (D-09) — no server-side
				// squadId query param exists on this endpoint.
				metrics = filterBySquadID(metrics, squadID)
			}
			if len(metrics) == 0 {
				if cmd.Output.IsJSON() {
					return cmd.Output.RenderJSON([]interface{}{})
				}
				fmt.Fprintln(c.OutOrStdout(), "No metrics found.")
				return nil
			}
			return cmd.Output.Render(completionsTableDef, toCompletionRows(metrics), metrics)
		},
	}

	c.Flags().StringVar(&squadID, "squad-id", "", "Filter to a single squad (client-side, exact match on squadId — no server-side squad filter exists on this endpoint)")
	c.Flags().StringVar(&transactionID, "transaction-id", "", "Find completions by the exact transactionId you sent (server-side). Without --from/--to, searches all time instead of the last 24 hours")
	c.Flags().StringVar(&traceID, "trace-id", "", "Find completions by the exact traceId you sent (server-side). Without --from/--to, searches all time instead of the last 24 hours")
	cmd.AddListFlags(c)

	// MTR-06 platform-host completion-detail lookups (D-05: extend this
	// existing `metrics completions` group rather than a new top-level
	// group). All three stay on the existing platform base URL/x-api-key
	// auth — no bearer-auth flag flip, no analytics base.
	c.AddCommand(newCompletionsGetCmd(), newCompletionsPromptsCmd(), newCompletionsReferenceDataCmd())
	return c
}

// refuseBlank refuses an id flag whose value is empty or only whitespace. A
// non-blank value is returned to the caller untrimmed: ids are opaque.
func refuseBlank(flag, value string) error {
	if strings.TrimSpace(value) != "" {
		return nil
	}
	return &apierrors.ValidationError{Message: "--" + flag + " must not be empty"}
}

// newCompletionsGetCmd returns `revenium metrics completions get <id>`.
//
// The argument is first read as the transactionId the sender supplied, through
// the list endpoint's transactionId filter with no time window and every page
// fetched, so the count of matches is complete. A returned row counts as a
// match only when its transactionId is the argument exactly, so a host that
// ignores or loosens the filter cannot change the count. One match is
// rendered as the record. Several are refused: get never picks one of them.
// No match falls
// back to GET .../completions/{id}, reading the argument as the hashed id
// shown in --json output. A list failure is returned before the rows are
// looked at, so a failed request is never read as zero matches.
//
// The argument is checked as a path segment only just before the hashed-id
// fallback, because the list sends it as a query value, where any
// transactionId is safe.
func newCompletionsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get one AI completion by the transactionId you sent, or by its hashed id",
		Long: `Get one AI completion by the transactionId you sent with it.

get searches all time and every page for completions carrying that
transactionId:
  - one match prints that completion;
  - several matches are refused with exit 4 and listed by hashed id, with
    requestTime, model, provider and cost, so you can pick one;
  - no match falls back to reading the argument as the hashed id shown in
    the "id" key of --json output;
  - no match either way exits 3.

An argument holding ?, &, #, % or ../, or one that is exactly ., ..,
reference-data or export (the API's own routes beside the hashed id),
cannot be a hashed id, so it is looked up as a transactionId only.

A UUID is refused: it is the event id a metering send returns, not the id
of a stored completion. Use "revenium metrics completions --transaction-id
<uuid>" if the UUID is your transactionId.

--from and --to are refused. To narrow by time, use "revenium metrics
completions --transaction-id <id> --from <start> --to <end>".`,
		Args: cobra.ExactArgs(1),
		Example: `  # By the transactionId you sent
  revenium metrics completions get txn-abc123

  # By the hashed id shown in --json output
  revenium metrics completions get l3KWol

  # As JSON
  revenium metrics completions get txn-abc123 --json`,
		RunE: func(c *cobra.Command, args []string) error {
			// Every refusal that needs no server answer comes first and
			// costs no request.
			if err := blankIDRefusal(args[0]); err != nil {
				return err
			}
			if err := controlIDRefusal(args[0]); err != nil {
				return err
			}
			if fromFlag != "" || toFlag != "" {
				return windowRefusal()
			}
			if isEventUUID(args[0]) {
				return eventUUIDRefusal(args[0])
			}
			rows, err := listCompletionsByTransactionID(c.Context(), args[0])
			if err != nil {
				return err
			}
			rows = keepExactID(rows, "transactionId", args[0])
			switch len(rows) {
			case 1:
				return cmd.Output.Render(completionsTableDef, toCompletionRows(rows), rows[0])
			case 0:
				if !canBeHashedID(args[0]) {
					return noCompletionMatch(args[0])
				}
				m, err := getCompletionByHashedID(c.Context(), args[0])
				if err != nil {
					if isHashedIDMiss(err) {
						return noCompletionMatch(args[0])
					}
					return err
				}
				// Sibling routes under the same parent path answer 200
				// with other data, and a completion record always carries
				// its hashed id, so an answer without one is not this
				// record.
				if str(m, "id") == "" {
					return noCompletionMatch(args[0])
				}
				return cmd.Output.Render(completionsTableDef, toCompletionRows([]map[string]interface{}{m}), m)
			default:
				return completionAmbiguity(args[0], rows)
			}
		},
	}
}

// listCompletionsByTransactionID returns the rows the list answers for
// transactionId=<txID>, across all pages and all time. The caller checks each
// row's transactionId. It is kept apart from getCompletionByHashedID so the
// query key belongs to the list call alone.
func listCompletionsByTransactionID(ctx context.Context, txID string) ([]map[string]interface{}, error) {
	q := url.Values{}
	q.Set("transactionId", txID)
	path := "/v2/api/sources/metrics/ai/completions?" + q.Encode()
	var rows []map[string]interface{}
	opts := api.ListOptions{Page: -1, PageSize: -1, FetchAll: true}
	if err := cmd.APIClient.DoList(ctx, path, opts, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// getCompletionByHashedID reads one completion by the hashed id the API
// assigns it (the "id" key in --json output).
func getCompletionByHashedID(ctx context.Context, id string) (map[string]interface{}, error) {
	path := fmt.Sprintf("/v2/api/sources/metrics/ai/completions/%s", url.PathEscape(id))
	var m map[string]interface{}
	if err := cmd.APIClient.Do(ctx, "GET", path, nil, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// newCompletionsPromptsCmd returns `revenium metrics completions prompts <id>`,
// where the argument is the hashed id the API assigns a completion (the "id"
// key in --json output), not the transactionId the sender supplied.
// Endpoint: GET /v2/api/sources/metrics/ai/completions/{id}/prompts (platform
// host). Response is a single PromptDataResource object (systemPrompt,
// inputMessages, outputResponse, promptsTruncated) per the live platform
// spec — NOT a list, so this uses single-object Do (not DoList).
func newCompletionsPromptsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "prompts <id>",
		Short: "Get prompt data for an AI completion by its hashed id",
		Long: `Print the stored prompt data of one AI completion. The argument is the
hashed id shown in the "id" key of --json output, not the transactionId
you sent.

To find the hashed id from a transactionId, run:
  revenium metrics completions get <transactionId> --json`,
		Args: cobra.MatchAll(cobra.ExactArgs(1), cmd.ValidResourceID),
		Example: `  # By the hashed id shown in the "id" key of --json output
  revenium metrics completions prompts l3KWol`,
		RunE: func(c *cobra.Command, args []string) error {
			path := fmt.Sprintf("/v2/api/sources/metrics/ai/completions/%s/prompts", url.PathEscape(args[0]))
			var p map[string]interface{}
			if err := cmd.APIClient.Do(c.Context(), "GET", path, nil, &p); err != nil {
				return err
			}
			rows := [][]string{
				{"System Prompt", str(p, "systemPrompt")},
				{"Input Messages", str(p, "inputMessages")},
				{"Output Response", str(p, "outputResponse")},
				{"Prompts Truncated", str(p, "promptsTruncated")},
			}
			return cmd.Output.Render(promptsTableDef, rows, p)
		},
	}
}

// newCompletionsReferenceDataCmd returns `revenium metrics completions reference-data`.
// Endpoint: GET /v2/api/sources/metrics/ai/completions/reference-data
// (platform host, no id/args). Response is a single AICompletionMetricReferenceData
// object with two string-array fields (traceTypes, stopReasons) — rendered as
// a 2-row key/value table with each array comma-joined.
func newCompletionsReferenceDataCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reference-data",
		Short: "Get reference data for AI completion metric search filters",
		Args:  cobra.NoArgs,
		Example: `  # Get completion search-filter reference data (trace types, stop reasons)
  revenium metrics completions reference-data`,
		RunE: func(c *cobra.Command, args []string) error {
			var r map[string]interface{}
			if err := cmd.APIClient.Do(c.Context(), "GET", "/v2/api/sources/metrics/ai/completions/reference-data", nil, &r); err != nil {
				return err
			}
			rows := [][]string{
				{"Trace Types", joinStrList(r, "traceTypes")},
				{"Stop Reasons", joinStrList(r, "stopReasons")},
			}
			return cmd.Output.Render(referenceDataTableDef, rows, r)
		},
	}
}

// joinStrList extracts a []interface{} of strings from a map and comma-joins
// them for display. Returns "" for a missing/empty/non-array key.
func joinStrList(m map[string]interface{}, key string) string {
	raw, ok := m[key].([]interface{})
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(raw))
	for _, v := range raw {
		if v != nil {
			parts = append(parts, fmt.Sprint(v))
		}
	}
	return strings.Join(parts, ", ")
}

func toCompletionRows(metrics []map[string]interface{}) [][]string {
	rows := make([][]string, len(metrics))
	for i, m := range metrics {
		rows[i] = []string{
			str(m, "transactionId"),
			str(m, "model"),
			formatNumber(floatVal(m, "inputTokenCount")),
			formatNumber(floatVal(m, "outputTokenCount")),
			formatNumber(floatVal(m, "cacheReadTokenCount")),
			formatNumber(floatVal(m, "reasoningTokenCount")),
			formatDuration(floatVal(m, "timeToFirstToken")),
			formatNumber(floatVal(m, "tokensPerMinute")),
			formatDuration(floatVal(m, "requestDuration")),
			str(m, "stopReason"),
			formatCost(floatVal(m, "totalCost")),
			nestedStr(m, "organization", "label"),
			str(m, "agent"),
			nestedStr(m, "subscriberCredential", "label"),
			squadCell(m),
		}
	}
	return rows
}
