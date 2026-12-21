package squads

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	rerrors "github.com/revenium/revenium-cli/internal/errors"
)

func init() { Cmd.AddCommand(newExecutionsCmd()) }

// newExecutionsCmd returns the `revenium squads executions [groupId]`
// subcommand (SQUAD-08, D-02/D-03). It is one overloaded command: the
// presence/absence of the positional arg switches the endpoint (D-03).
//
//   - No arg: flat executions feed across all squads
//     (GET /v2/api/squads), delegating to the shared cmd.FetchSquadExecutions
//     helper so this branch never diverges from the deprecated
//     `revenium metrics squads` command's fetch/render logic (D-04).
//   - One arg <groupId>: executions within one squad group
//     (GET /v2/api/squads/entities/{groupId}/executions), every page
//     aggregated and rendered through the same table as the flat branch —
//     see runGroupExecutions. <groupId> is the squad-group hash id from the
//     ID column of `revenium squads list`.
//
// History: the group branch was held behind an error until a live identity
// check could run against a team with squad-group data. That check confirmed
// {groupId} is the squad-group hash id from `squads list`, the same id the
// server's own self-link for each group uses.
func newExecutionsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "executions [groupId]",
		Short: "List squad executions (flat, or within one squad group)",
		Long: `List squad executions.

With no argument, lists the flat executions feed across all squads
(GET /v2/api/squads) -- the same underlying fetch used by the deprecated
"revenium metrics squads" command.

With a <groupId> argument, lists the executions of one squad group
(GET /v2/api/squads/entities/{groupId}/executions), fetching every page.
<groupId> is a value from the ID column of "revenium squads list": it is
not the squad ID that "squads get" and "squads timeline" take, and not an
execution ID. Both commands use the server's THIRTY_DAYS window unless
--period is passed, so pass the same --period to both: a group listed under
--period NINETY_DAYS can have no executions in the default window.`,
		Args: cobra.MaximumNArgs(1),
		Example: `  # List flat executions across all squads
  revenium squads executions

  # Scope to a period
  revenium squads executions --period SEVEN_DAYS

  # Executions of one squad group: take its ID from 'squads list' with the same period
  revenium squads list --period NINETY_DAYS
  revenium squads executions JMwX9g4 --period NINETY_DAYS`,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return runFlatExecutions(c)
			}
			return runGroupExecutions(c, args)
		},
	}
	return c
}

// runFlatExecutions handles the no-arg branch: GET /v2/api/squads via the
// shared helper (D-04) — never duplicate this fetch/render logic here.
func runFlatExecutions(c *cobra.Command) error {
	metrics, err := cmd.FetchSquadExecutions(c.Context(), periodFlag)
	if err != nil {
		return err
	}
	return renderSquadExecutions(c, metrics)
}

// runGroupExecutions handles the with-arg branch: GET
// /v2/api/squads/entities/{groupId}/executions, where {groupId} is the
// squad-group hash id from `revenium squads list`.
//
// T-2-01 mitigation: cmd.ValidResourceID runs first (MaximumNArgs cannot
// compose with MatchAll), so an empty, traversal or otherwise malformed id is
// refused before any request; url.PathEscape then sends the id as exactly one
// path segment, byte for byte.
//
// Every page is fetched in every output mode, --json included: Page -1 with
// FetchAll is what makes DoList aggregate (a zero Page fetches one page and
// would present it as the whole result). Never route this branch through
// cmd.FetchSquadExecutions, which fetches one page. The rows then go through
// the same renderSquadExecutions path as the flat branch.
func runGroupExecutions(c *cobra.Command, args []string) error {
	if err := cmd.ValidResourceID(c, args); err != nil {
		return err
	}
	path := buildSquadsPath(fmt.Sprintf("/v2/api/squads/entities/%s/executions", url.PathEscape(args[0])))
	var metrics []map[string]interface{}
	if err := cmd.APIClient.DoList(c.Context(), path, api.ListOptions{Page: -1, PageSize: 100, FetchAll: true}, &metrics); err != nil {
		return withGroupIDHint(err)
	}
	return renderSquadExecutions(c, metrics)
}

// groupIDHint says where a squad group ID comes from. It is a constant, so
// nothing the operator typed is ever interpolated into it.
const groupIDHint = "The argument must be a squad group ID from the ID column of 'revenium squads list' " +
	"(run it with the same --period). It is not the squad ID that 'squads get' and " +
	"'squads timeline' take, and not an execution ID."

// withGroupIDHint appends groupIDHint to a 400 from the group endpoint. Any
// other error is returned as the identical value.
//
// What was observed: on dev the server answers an id from the wrong id space
// (a squad ID, an execution ID, a typo) with HTTP 400 and the message
// "Couldn't decode: <arg>". The hint is gated on the status alone: --period
// is validated locally before any request, so the group id is the only free
// input on this call and a 400 is almost certainly about it.
//
// Why the hint is a %w wrap: main.go's error reporter renders the
// whole err.Error() chain in both table and --json mode, and finds the status
// and exit code through errors.As. So the server's own words stay first, the
// exit code stays 4, and the original *APIError (every field, diagnostic
// headers included) and any wrapping already around it survive untouched.
func withGroupIDHint(err error) error {
	var apiErr *rerrors.APIError
	if !stderrors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		return err
	}
	return fmt.Errorf("%w\n\n%s", err, groupIDHint)
}

// renderSquadExecutions renders the shared executions table (both branches
// use the same columns per D-04's shared SquadExecutionsTableDef), with the
// standard empty-result exit-0 shape.
func renderSquadExecutions(c *cobra.Command, metrics []map[string]interface{}) error {
	if len(metrics) == 0 {
		if cmd.Output.IsJSON() {
			return cmd.Output.RenderJSON([]interface{}{})
		}
		fmt.Fprintln(c.OutOrStdout(), "No executions found.")
		return nil
	}
	return cmd.Output.Render(cmd.SquadExecutionsTableDef, cmd.ToSquadExecutionRows(metrics), metrics)
}
