package guardrails

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	"github.com/revenium/revenium-cli/internal/dryrun"
	"github.com/revenium/revenium-cli/internal/output"
)

// TestBudgetRulesCreate verifies that `revenium guardrails budget-rules create`
// POSTs the seven required fields plus the given --group-by to
// /v2/api/ai/cost-controls and OMITS the optional fields (shadowMode, enabled)
// when their flags were not passed.
func TestBudgetRulesCreate(t *testing.T) {
	var received map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/v2/api/ai/cost-controls", r.URL.Path)
		bodyBytes, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(bodyBytes, &received))

		// The seven required keys and the given groupBy, with the exact
		// CLI-passed values.
		assert.Equal(t, "Q3 OpenAI Budget", received["name"])
		assert.Equal(t, "Caps monthly OpenAI spend", received["description"])
		assert.Equal(t, "TOTAL_COST", received["metricType"])
		assert.Equal(t, "MONTHLY", received["windowType"])
		assert.Equal(t, "BLOCK", received["action"])
		assert.Equal(t, "MODEL", received["groupBy"])
		assert.Equal(t, 800.0, received["warnThreshold"])
		assert.Equal(t, 1000.0, received["hardLimit"])

		// Optional fields must NOT be present (proves Flags().Changed gating).
		_, hasShadow := received["shadowMode"]
		assert.False(t, hasShadow, "shadowMode must not be sent when --shadow-mode not provided")
		_, hasEnabled := received["enabled"]
		assert.False(t, hasEnabled, "enabled must not be sent when --enabled not provided")

		// PLAN 260524-kvj must-have: neither --filter nor --filters-json passed →
		// the "filters" key must not appear in the body (no empty array leak).
		_, hasFilters := received["filters"]
		assert.False(t, hasFilters, "filters must not be sent when no filter flag was provided")
		_, hasChans := received["notificationChannelIds"]
		assert.False(t, hasChans, "notificationChannelIds must not be sent when --notification-channel-id was not provided")

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"jR2kmLs","name":"Q3 OpenAI Budget","enabled":true,"_links":{}}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetRulesCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{
		"--name", "Q3 OpenAI Budget",
		"--description", "Caps monthly OpenAI spend",
		"--metric-type", "TOTAL_COST",
		"--window-type", "MONTHLY",
		"--action", "BLOCK",
		"--group-by", "MODEL",
		"--warn-threshold", "800",
		"--hard-limit", "1000",
	})

	require.NoError(t, c.Execute())

	// renderRule should print the created rule's id.
	assert.Contains(t, buf.String(), "jR2kmLs")
}

// budgetRulesCreateBlockArgs is a blocking create with every required flag
// and no --group-by.
func budgetRulesCreateBlockArgs() []string {
	return []string{
		"--name", "Q3 OpenAI Budget",
		"--description", "Caps monthly OpenAI spend",
		"--metric-type", "TOTAL_COST",
		"--window-type", "MONTHLY",
		"--action", "BLOCK",
		"--warn-threshold", "800",
		"--hard-limit", "1000",
	}
}

// budgetRulesCreateRecorder runs the create command against a stub that
// decodes every POST body, and returns the bodies it received, the command's
// output and its error.
func budgetRulesCreateRecorder(t *testing.T, args []string) ([]map[string]interface{}, string, error) {
	t.Helper()
	var bodies []map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/v2/api/ai/cost-controls", r.URL.Path)
		bodyBytes, _ := io.ReadAll(r.Body)
		var received map[string]interface{}
		require.NoError(t, json.Unmarshal(bodyBytes, &received))
		bodies = append(bodies, received)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"jR2kmLs","name":"Q3 OpenAI Budget","enabled":true,"_links":{}}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetRulesCreateCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs(args)
	err := c.Execute()
	return bodies, buf.String(), err
}

// TestBudgetRulesCreateBlockWithoutGroupBy proves a blocking rule with no
// grouping can be created: --group-by is optional, and when it is not given
// the POST body carries no groupBy key at all. The API refuses a grouping on a
// blocking rule, so sending one unasked would make every blocking create fail.
func TestBudgetRulesCreateBlockWithoutGroupBy(t *testing.T) {
	bodies, out, err := budgetRulesCreateRecorder(t, budgetRulesCreateBlockArgs())
	require.NoError(t, err)
	require.Len(t, bodies, 1, "exactly one POST")
	received := bodies[0]

	keys := make([]string, 0, len(received))
	for k := range received {
		keys = append(keys, k)
	}
	assert.ElementsMatch(t,
		[]string{"name", "description", "metricType", "windowType", "action", "warnThreshold", "hardLimit"},
		keys, "body must hold exactly the seven always-sent keys")
	assert.Equal(t, "BLOCK", received["action"])
	_, ok := received["groupBy"]
	assert.False(t, ok, "groupBy must not be sent when --group-by was not given")
	assert.Contains(t, out, "jR2kmLs")
}

// TestBudgetRulesCreateGroupByReachesTheAPI proves a given --group-by is still
// sent, also beside --action BLOCK: the CLI does not refuse that pairing on
// its own, the server's answer decides. An explicit empty value counts as
// given and reaches the API too.
func TestBudgetRulesCreateGroupByReachesTheAPI(t *testing.T) {
	t.Run("MODEL with BLOCK", func(t *testing.T) {
		bodies, _, err := budgetRulesCreateRecorder(t, append(budgetRulesCreateBlockArgs(), "--group-by", "MODEL"))
		require.NoError(t, err)
		require.Len(t, bodies, 1, "exactly one POST")
		assert.Equal(t, "MODEL", bodies[0]["groupBy"])
		assert.Equal(t, "BLOCK", bodies[0]["action"])
	})
	t.Run("explicit empty value", func(t *testing.T) {
		bodies, _, err := budgetRulesCreateRecorder(t, append(budgetRulesCreateBlockArgs(), "--group-by", ""))
		require.NoError(t, err)
		require.Len(t, bodies, 1, "exactly one POST")
		v, ok := bodies[0]["groupBy"]
		require.True(t, ok, "an explicit --group-by \"\" must reach the API")
		assert.Equal(t, "", v)
	})
}

// TestBudgetRulesCreateGroupByOptional proves the group-by flag carries no
// required annotation, the one that both `--help` and `revenium schema` read
// to mark a flag required, and that its usage text does not call it required.
// The seven required flags keep the annotation.
func TestBudgetRulesCreateGroupByOptional(t *testing.T) {
	c := newBudgetRulesCreateCmd()

	groupBy := c.Flags().Lookup("group-by")
	require.NotNil(t, groupBy)
	_, annotated := groupBy.Annotations[cobra.BashCompOneRequiredFlag]
	assert.False(t, annotated, "group-by must not carry the required annotation")
	assert.NotContains(t, strings.ToLower(groupBy.Usage), "required")

	for _, name := range []string{"name", "description", "metric-type", "window-type", "action", "warn-threshold", "hard-limit"} {
		f := c.Flags().Lookup(name)
		require.NotNil(t, f, name)
		assert.Equal(t, []string{"true"}, f.Annotations[cobra.BashCompOneRequiredFlag],
			"%s must stay a required flag", name)
	}
}

// budgetRulesGroupedBlockingCreates returns every create command in a help
// text that pairs --group-by with a blocking action. It first joins each
// backslash-plus-newline continuation, so a multi-line example reads as one
// command. A create line with --group-by is blocking unless it names
// --action WARN_ONLY and does not also name --action BLOCK: with no --action
// at all the rule takes the BLOCK default.
func budgetRulesGroupedBlockingCreates(text string) []string {
	joined := strings.ReplaceAll(text, "\\\n", " ")
	var found []string
	for _, line := range strings.Split(joined, "\n") {
		if !strings.Contains(line, "budget-rules create") || !strings.Contains(line, "--group-by") {
			continue
		}
		if strings.Contains(line, "--action WARN_ONLY") && !strings.Contains(line, "--action BLOCK") {
			continue
		}
		found = append(found, strings.TrimSpace(line))
	}
	return found
}

// TestBudgetRulesExamplesNeverGroupABlock fails the moment a create example,
// the parent budget-rules example or the org-unit preview's help pairs
// --group-by with a blocking create: --action BLOCK, or no --action at all,
// since BLOCK is the default. The API refuses a grouping on a blocking rule.
// It also requires the preview help to name the non-blocking grouped create,
// so a reader can make the rule the preview counts.
func TestBudgetRulesExamplesNeverGroupABlock(t *testing.T) {
	createExample := newBudgetRulesCreateCmd().Example
	previewLong := newOrgUnitGroupPreviewCmd().Long
	assert.NotContains(t, createExample, "--group-by")
	assert.NotContains(t, budgetRulesCmd.Example, "--group-by")
	assert.Contains(t, previewLong, "budget-rules create --action WARN_ONLY --group-by ORG_UNIT")

	for name, text := range map[string]string{
		"create Example":        createExample,
		"budget-rules Example":  budgetRulesCmd.Example,
		"org-unit preview Long": previewLong,
	} {
		assert.Empty(t, budgetRulesGroupedBlockingCreates(text),
			"%s pairs --group-by with a blocking create", name)
	}

	// Control: the create examples are still the four blocking rules.
	assert.Equal(t, 4, strings.Count(createExample, "--action BLOCK"))
}

// TestBudgetRulesGroupedBlockingCreates proves the grouped-blocking-create
// check is not vacuous: it reports every shape of a create that pairs
// --group-by with a blocking action, and accepts the WARN_ONLY guidance and a
// blocking create with no grouping.
func TestBudgetRulesGroupedBlockingCreates(t *testing.T) {
	cases := []struct {
		name string
		text string
		want int
	}{
		{
			name: "BLOCK with --group-by on one line",
			text: "revenium guardrails budget-rules create --action BLOCK --group-by MODEL",
			want: 1,
		},
		{
			name: "--group-by with no --action takes the BLOCK default",
			text: "revenium guardrails budget-rules create --name X --group-by MODEL",
			want: 1,
		},
		{
			name: "backslash-continued BLOCK example",
			text: "  revenium guardrails budget-rules create \\\n    --action BLOCK \\\n    --group-by MODEL",
			want: 1,
		},
		{
			name: "WARN_ONLY and BLOCK both named",
			text: "revenium guardrails budget-rules create --action WARN_ONLY --action BLOCK --group-by MODEL",
			want: 1,
		},
		{
			name: "WARN_ONLY guidance in prose",
			text: "write it with 'revenium guardrails budget-rules create --action WARN_ONLY --group-by ORG_UNIT ...'",
			want: 0,
		},
		{
			name: "BLOCK with no grouping",
			text: "revenium guardrails budget-rules create --action BLOCK --hard-limit 10",
			want: 0,
		},
		{
			name: "one WARN_ONLY-grouped and one BLOCK-grouped command",
			text: "revenium guardrails budget-rules create --action WARN_ONLY --group-by ORG_UNIT\n" +
				"revenium guardrails budget-rules create --action BLOCK --group-by MODEL",
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := budgetRulesGroupedBlockingCreates(tc.text)
			assert.Len(t, got, tc.want, "reported: %q", got)
		})
	}
}

// TestBudgetRulesCreateMissingRequired is the LOAD-BEARING GRDR-03 assertion:
// omitting any one of the seven required flags must error at the Cobra
// MarkFlagRequired layer BEFORE any HTTP round-trip. This prevents
// under-specified creates from producing server-side 400 spam (T-14-03-05).
//
// Per RESEARCH §"Required test files", we omit --hard-limit.
func TestBudgetRulesCreateMissingRequired(t *testing.T) {
	var buf bytes.Buffer
	// Configure an unreachable URL — if the test accidentally issues HTTP,
	// the dial would fail with a different error than the Cobra one we expect.
	cmd.APIClient = api.NewClient("http://unused", "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetRulesCreateCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	// Deliberately omit --hard-limit (one of the seven required flags).
	c.SetArgs([]string{
		"--name", "X",
		"--description", "Y",
		"--metric-type", "TOTAL_COST",
		"--window-type", "MONTHLY",
		"--action", "BLOCK",
		"--group-by", "MODEL",
		"--warn-threshold", "800",
	})

	err := c.Execute()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "hard-limit",
		"missing-flag error must name 'hard-limit' so users know what to add")
}

// TestBudgetRulesCreateDryRun pins the dry-run output contract by invoking
// dryrun.Render DIRECTLY with the exact path/verb/resource/body shape that
// budget_rules_create.go's RunE passes in the dry-run branch.
//
// Precedent: cmd/jobs/outcome_test.go TestOutcomeDryRun — the cmd.DryRun()
// global flag has no exported setter, so we test the dry-run render contract
// instead of the cmd.DryRun() toggle. The branch itself is a structurally
// trivial single `if`; its integration is covered by manual smoke per
// 14-VALIDATION.md.
func TestBudgetRulesCreateDryRun(t *testing.T) {
	var buf bytes.Buffer
	out := output.NewWithWriter(&buf, &buf, false, false)

	// The exact body budget_rules_create.go's RunE constructs when all seven
	// required flags are supplied and no optional flags are passed.
	body := map[string]interface{}{
		"name":          "Q3 OpenAI Budget",
		"description":   "Caps monthly OpenAI spend",
		"metricType":    "TOTAL_COST",
		"windowType":    "MONTHLY",
		"action":        "BLOCK",
		"warnThreshold": 800.0,
		"hardLimit":     1000.0,
	}

	err := dryrun.Render(out, "create", "budget rule", "/v2/api/ai/cost-controls", body)
	require.NoError(t, err)

	rendered := buf.String()
	// Header line — verifies verb + resource words survive the dryrun format.
	assert.Contains(t, rendered, "Dry run: create budget rule")
	// Path round-trip.
	assert.Contains(t, rendered, "/v2/api/ai/cost-controls")
	// At least one body key visible (proves body payload was rendered).
	assert.Contains(t, rendered, "metricType")
	// Footer — matches internal/dryrun/dryrun.go.
	assert.Contains(t, rendered, "No changes were made.")
}

// TestBudgetRulesCreateOptionalFlags confirms the inverse of TestBudgetRulesCreate:
// when --shadow-mode and --enabled ARE passed, those keys MUST appear in the
// request body with the supplied values. Proves c.Flags().Changed gating
// correctly distinguishes "user passed the flag" from "default value".
func TestBudgetRulesCreateOptionalFlags(t *testing.T) {
	var received map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/v2/api/ai/cost-controls", r.URL.Path)
		bodyBytes, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(bodyBytes, &received))

		// Optional flags ARE present this time, with the supplied values.
		assert.Equal(t, true, received["shadowMode"])
		assert.Equal(t, false, received["enabled"])

		// Required fields still present — sanity check that gating optional
		// fields didn't accidentally remove required ones.
		assert.Equal(t, "Q3 OpenAI Budget", received["name"])
		assert.Equal(t, 1000.0, received["hardLimit"])

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"jR2kmLs","name":"Q3 OpenAI Budget","enabled":false,"_links":{}}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetRulesCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{
		"--name", "Q3 OpenAI Budget",
		"--description", "Caps monthly OpenAI spend",
		"--metric-type", "TOTAL_COST",
		"--window-type", "MONTHLY",
		"--action", "BLOCK",
		"--group-by", "MODEL",
		"--warn-threshold", "800",
		"--hard-limit", "1000",
		"--shadow-mode",
		"--enabled=false",
	})

	require.NoError(t, c.Execute())
	assert.Contains(t, buf.String(), "jR2kmLs")
}

// TestBudgetRulesCreateWithFilters proves --filter dim:op:val flags compose
// into a JSON array of {dimension,operator,value} maps on the POST body, and
// --notification-channel-id flags compose into a JSON string array. Per
// PLAN 260524-kvj must-haves the on-wire shape is the load-bearing contract.
func TestBudgetRulesCreateWithFilters(t *testing.T) {
	var received map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(bodyBytes, &received))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"jR2kmLs","name":"X","enabled":true}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetRulesCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{
		"--name", "X",
		"--description", "Y",
		"--metric-type", "TOTAL_COST",
		"--window-type", "MONTHLY",
		"--action", "BLOCK",
		"--group-by", "MODEL",
		"--warn-threshold", "800",
		"--hard-limit", "1000",
		"--filter", "MODEL:IS:gpt-4",
		"--filter", "PROVIDER:IS:openai",
		"--notification-channel-id", "chan-1",
		"--notification-channel-id", "chan-2",
	})

	require.NoError(t, c.Execute())

	// filters: 2-element array of {dimension, operator, value} maps.
	rawFilters, ok := received["filters"].([]interface{})
	require.True(t, ok, "filters must be a JSON array")
	require.Len(t, rawFilters, 2)
	f0 := rawFilters[0].(map[string]interface{})
	assert.Equal(t, "MODEL", f0["dimension"])
	assert.Equal(t, "IS", f0["operator"])
	assert.Equal(t, "gpt-4", f0["value"])
	f1 := rawFilters[1].(map[string]interface{})
	assert.Equal(t, "PROVIDER", f1["dimension"])
	assert.Equal(t, "IS", f1["operator"])
	assert.Equal(t, "openai", f1["value"])

	// notificationChannelIds: flat string array preserving input order.
	rawChans, ok := received["notificationChannelIds"].([]interface{})
	require.True(t, ok, "notificationChannelIds must be a JSON array")
	require.Len(t, rawChans, 2)
	assert.Equal(t, "chan-1", rawChans[0])
	assert.Equal(t, "chan-2", rawChans[1])
}

// TestBudgetRulesCreateWithFiltersJSON proves --filters-json is parsed and
// emitted verbatim, exercising the escape-hatch path for callers that need
// shapes outside the dim:op:val convention.
func TestBudgetRulesCreateWithFiltersJSON(t *testing.T) {
	var received map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(bodyBytes, &received))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"jR2kmLs","name":"X","enabled":true}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetRulesCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{
		"--name", "X",
		"--description", "Y",
		"--metric-type", "TOTAL_COST",
		"--window-type", "MONTHLY",
		"--action", "BLOCK",
		"--group-by", "MODEL",
		"--warn-threshold", "800",
		"--hard-limit", "1000",
		"--filters-json", `[{"dimension":"MODEL","operator":"IS","value":"gpt-4"}]`,
	})

	require.NoError(t, c.Execute())

	rawFilters, ok := received["filters"].([]interface{})
	require.True(t, ok, "filters must be a JSON array")
	require.Len(t, rawFilters, 1)
	f0 := rawFilters[0].(map[string]interface{})
	assert.Equal(t, "MODEL", f0["dimension"])
	assert.Equal(t, "IS", f0["operator"])
	assert.Equal(t, "gpt-4", f0["value"])
}

// TestBudgetRulesCreateFiltersConflict proves that passing BOTH --filter and
// --filters-json in one invocation fails BEFORE any HTTP call (PLAN D-01
// locked). Uses the unreachable-URL pattern from TestBudgetRulesCreateMissing-
// Required — if the conflict check failed to short-circuit, the dial would
// surface a connection-refused error instead of the conflict-rejection message.
func TestBudgetRulesCreateFiltersConflict(t *testing.T) {
	var buf bytes.Buffer
	cmd.APIClient = api.NewClient("http://127.0.0.1:1", "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetRulesCreateCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs([]string{
		"--name", "X",
		"--description", "Y",
		"--metric-type", "TOTAL_COST",
		"--window-type", "MONTHLY",
		"--action", "BLOCK",
		"--group-by", "MODEL",
		"--warn-threshold", "800",
		"--hard-limit", "1000",
		"--filter", "MODEL:IS:gpt-4",
		"--filters-json", `[{"dimension":"MODEL","operator":"IS","value":"gpt-4"}]`,
	})

	err := c.Execute()
	require.Error(t, err)
	// Both flag names must appear in the message so users know which two
	// flags to reconcile.
	assert.Contains(t, err.Error(), "--filter")
	assert.Contains(t, err.Error(), "--filters-json")
}
