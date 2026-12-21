package guardrails

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// TestOrgUnitGroupPreviewFieldsNarrowsTable proves guardrails
// org-unit-group-preview narrows its Sub-teams table under --fields, prints
// the Sub-teams heading only when that table draws something, and refuses a
// selection that matches nothing. The count sentence qualifies the table, so
// a refused selection prints nothing at all.
func TestOrgUnitGroupPreviewFieldsNarrowsTable(t *testing.T) {
	const countSentence = "A department-scoped budget rule would independently cap 3 sub-teams."

	run := func(t *testing.T, fields []string) (string, error) {
		t.Helper()
		log := &previewRequestLog{}
		srv := newPreviewStub(t, log, http.StatusOK, previewFixture)

		var out, errOut bytes.Buffer
		cmd.APIClient = api.NewClient(srv.URL, "test-key", "team-1", "", "", false)
		cmd.Output = output.NewWithWriter(&out, &errOut, false, false)
		cmd.Output.SetFields(fields)

		c := newOrgUnitGroupPreviewCmd()
		c.SetOut(&out)
		c.SetErr(&errOut)
		c.SetArgs([]string{"--parent-org-unit-id", "40"})
		require.NoError(t, c.Execute())
		return previewANSIRE.ReplaceAllString(out.String(), ""), cmd.Output.CheckFields()
	}

	lines := func(out string) []string {
		ls := strings.Split(out, "\n")
		for i, l := range ls {
			ls[i] = strings.TrimSpace(l)
		}
		return ls
	}

	t.Run("label only", func(t *testing.T) {
		out, verdict := run(t, []string{"label"})

		assert.Contains(t, lines(out), countSentence)
		assert.Contains(t, lines(out), "Sub-teams")
		cells := previewTableCells(out)
		require.Len(t, cells, 4, "one header row and three sub-team rows")
		assert.Equal(t, []string{"Label"}, cells[0])
		assert.Equal(t, []string{"Platform Engineering"}, cells[1])
		assert.NoError(t, verdict)
	})

	t.Run("nothing matches", func(t *testing.T) {
		out, verdict := run(t, []string{"zzz"})

		assert.Empty(t, out, "a refused read prints nothing: no count sentence, no heading, no table")

		require.Error(t, verdict)
		var ve *apierrors.ValidationError
		require.True(t, errors.As(verdict, &ve), "the refusal must be a validation error, got %T", verdict)
		assert.Equal(t, 4, apierrors.ExitCodeFor(verdict))
	})
}

// budgetRuleBlocksBody is a budget rule carrying both secondary blocks.
const budgetRuleBlocksBody = `{"id":"r1","name":"Budget","enabled":true,"created":"2026-01-01T00:00:00Z",` +
	`"filters":[{"dimension":"MODEL","operator":"IS","value":"gpt"}],"notificationChannelIds":["c1"]}`

// TestBudgetRuleBlocksFollowTheSelection proves budget-rules get selects its
// Filters and Notification channels blocks by the response keys they show, so
// the same name selects a block in a table as it selects the key under --json,
// a block name draws no warning, and a list naming neither the table nor a
// block prints nothing and exits 4.
func TestBudgetRuleBlocksFollowTheSelection(t *testing.T) {
	type result struct {
		out, errOut string
		verdict     error
	}
	run := func(t *testing.T, body string, jsonMode bool, fields []string) result {
		t.Helper()
		srv := newPreviewStub(t, &previewRequestLog{}, http.StatusOK, body)

		var out, errOut bytes.Buffer
		cmd.APIClient = api.NewClient(srv.URL, "test-key", "team-1", "", "", false)
		cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)
		cmd.Output.SetFields(fields)

		c := newBudgetRulesGetCmd()
		c.SetOut(&out)
		c.SetErr(&errOut)
		c.SetArgs([]string{"r1"})
		require.NoError(t, c.Execute())
		verdict := cmd.Output.CheckFields()
		return result{previewANSIRE.ReplaceAllString(out.String(), ""), errOut.String(), verdict}
	}
	requireRefused := func(t *testing.T, verdict error) {
		t.Helper()
		require.Error(t, verdict)
		var ve *apierrors.ValidationError
		require.True(t, errors.As(verdict, &ve), "the refusal must be a validation error, got %T", verdict)
		assert.Equal(t, 4, apierrors.ExitCodeFor(verdict))
	}

	t.Run("id draws the ID table and neither block", func(t *testing.T) {
		r := run(t, budgetRuleBlocksBody, false, []string{"id"})

		cells := previewTableCells(r.out)
		require.Len(t, cells, 2, "one header row and one rule row: %q", r.out)
		assert.Equal(t, []string{"ID"}, cells[0])
		assert.Equal(t, []string{"r1"}, cells[1])
		assert.NotContains(t, r.out, "Filters:")
		assert.NotContains(t, r.out, "Notification channels:")
		assert.NoError(t, r.verdict)
		assert.NotContains(t, r.errOut, "matched no column")
	})

	t.Run("filters prints the Filters block alone", func(t *testing.T) {
		r := run(t, budgetRuleBlocksBody, false, []string{"filters"})

		assert.Contains(t, r.out, "Filters:")
		assert.Contains(t, r.out, "  MODEL IS gpt")
		assert.Empty(t, previewTableCells(r.out), "no table is drawn: %q", r.out)
		assert.NotContains(t, r.out, "Notification channels:")
		assert.NoError(t, r.verdict)
		assert.Empty(t, r.errOut, "a block name is a match, not a warning")
	})

	t.Run("filters under json selects the filters key", func(t *testing.T) {
		r := run(t, budgetRuleBlocksBody, true, []string{"filters"})

		var doc map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(r.out), &doc), "stdout must be one JSON document: %q", r.out)
		keys := make([]string, 0, len(doc))
		for k := range doc {
			keys = append(keys, k)
		}
		assert.Equal(t, []string{"filters"}, keys)
		assert.NoError(t, r.verdict)
	})

	t.Run("id and notificationChannelIds draw the table and the channels block", func(t *testing.T) {
		r := run(t, budgetRuleBlocksBody, false, []string{"id", "notificationChannelIds"})

		cells := previewTableCells(r.out)
		require.Len(t, cells, 2, "one header row and one rule row: %q", r.out)
		assert.Equal(t, []string{"ID"}, cells[0])
		assert.Contains(t, r.out, "Notification channels:")
		assert.Contains(t, r.out, "  c1")
		assert.NotContains(t, r.out, "Filters:")
		assert.NoError(t, r.verdict)
		assert.Empty(t, r.errOut, "a block name is a match, not a warning")
	})

	t.Run("nothing matches", func(t *testing.T) {
		r := run(t, budgetRuleBlocksBody, false, []string{"zzz"})

		assert.Empty(t, r.out, "a refused read prints nothing: no table, no block")
		requireRefused(t, r.verdict)
	})

	t.Run("an absent filters key is not offered", func(t *testing.T) {
		const noFilters = `{"id":"r1","name":"Budget","enabled":true,"notificationChannelIds":["c1"]}`

		t.Run("table", func(t *testing.T) {
			r := run(t, noFilters, false, []string{"filters"})
			assert.Empty(t, r.out, "a refused read prints nothing")
			requireRefused(t, r.verdict)
		})
		t.Run("json", func(t *testing.T) {
			r := run(t, noFilters, true, []string{"filters"})
			requireRefused(t, r.verdict)
		})
	})
}

// TestBudgetRuleEmptyBlocksSayNone proves a --fields list that selects a
// budget-rule block whose key is present but empty prints the block heading
// and "(none)", so a selected block is never silent, while output with no
// --fields stays as it was.
func TestBudgetRuleEmptyBlocksSayNone(t *testing.T) {
	type result struct {
		out, errOut string
		verdict     error
	}
	run := func(t *testing.T, body string, fields []string) result {
		t.Helper()
		srv := newPreviewStub(t, &previewRequestLog{}, http.StatusOK, body)

		var out, errOut bytes.Buffer
		cmd.APIClient = api.NewClient(srv.URL, "test-key", "team-1", "", "", false)
		cmd.Output = output.NewWithWriter(&out, &errOut, false, false)
		cmd.Output.SetFields(fields)

		c := newBudgetRulesGetCmd()
		c.SetOut(&out)
		c.SetErr(&errOut)
		c.SetArgs([]string{"r1"})
		require.NoError(t, c.Execute())
		verdict := cmd.Output.CheckFields()
		return result{previewANSIRE.ReplaceAllString(out.String(), ""), errOut.String(), verdict}
	}

	t.Run("get --fields filters, filters []", func(t *testing.T) {
		const body = `{"id":"r1","name":"Budget","enabled":true,"filters":[],"notificationChannelIds":["c1"]}`
		r := run(t, body, []string{"filters"})

		assert.Contains(t, r.out, "Filters:\n  (none)")
		assert.Empty(t, previewTableCells(r.out), "no table is drawn: %q", r.out)
		assert.NotContains(t, r.out, "Notification channels:")
		assert.NoError(t, r.verdict)
		assert.Empty(t, r.errOut)
	})

	t.Run("get --fields filters, filters null", func(t *testing.T) {
		const body = `{"id":"r1","name":"Budget","enabled":true,"filters":null,"notificationChannelIds":["c1"]}`
		r := run(t, body, []string{"filters"})

		assert.Contains(t, r.out, "Filters:\n  (none)")
		assert.Empty(t, previewTableCells(r.out), "no table is drawn: %q", r.out)
		assert.NotContains(t, r.out, "Notification channels:")
		assert.NoError(t, r.verdict)
		assert.Empty(t, r.errOut)
	})

	t.Run("get --fields notificationChannelIds, channels []", func(t *testing.T) {
		const body = `{"id":"r1","name":"Budget","enabled":true,` +
			`"filters":[{"dimension":"MODEL","operator":"IS","value":"gpt"}],"notificationChannelIds":[]}`
		r := run(t, body, []string{"notificationChannelIds"})

		assert.Contains(t, r.out, "Notification channels:\n  (none)")
		assert.Empty(t, previewTableCells(r.out), "no table is drawn: %q", r.out)
		assert.NotContains(t, r.out, "Filters:")
		assert.NoError(t, r.verdict)
		assert.Empty(t, r.errOut)
	})

	t.Run("get with no --fields, both empty", func(t *testing.T) {
		const body = `{"id":"r1","name":"Budget","enabled":true,"filters":[],"notificationChannelIds":[]}`
		r := run(t, body, nil)

		cells := previewTableCells(r.out)
		require.Len(t, cells, 2, "one header row and one rule row: %q", r.out)
		assert.NotContains(t, r.out, "Filters:")
		assert.NotContains(t, r.out, "Notification channels:")
		assert.NotContains(t, r.out, "(none)")
		assert.NoError(t, r.verdict)
	})

	t.Run("update --fields filters, PATCH answers filters []", func(t *testing.T) {
		const body = `{"id":"r1","name":"New","enabled":true,"filters":[],"notificationChannelIds":["c1"]}`
		log := &previewRequestLog{}
		srv := newPreviewStub(t, log, http.StatusOK, body)

		var out, errOut bytes.Buffer
		cmd.APIClient = api.NewClient(srv.URL, "test-key", "team-1", "", "", false)
		cmd.Output = output.NewWithWriter(&out, &errOut, false, false)
		cmd.Output.SetFields([]string{"filters"})

		c := newBudgetRulesUpdateCmd()
		c.SetOut(&out)
		c.SetErr(&errOut)
		c.SetArgs([]string{"r1", "--name", "New"})
		require.NoError(t, c.Execute())

		calls, _ := log.snapshot()
		assert.Equal(t, []string{"PATCH /v2/api/ai/cost-controls/r1"}, calls)
		stdout := previewANSIRE.ReplaceAllString(out.String(), "")
		assert.Contains(t, stdout, "Filters:\n  (none)", "a successful change is confirmed, not silent")
		assert.NotContains(t, stdout, "Notification channels:")
		assert.NoError(t, cmd.Output.CheckFields())
	})

	t.Run("nothing matches", func(t *testing.T) {
		const body = `{"id":"r1","name":"Budget","enabled":true,"filters":[],"notificationChannelIds":[]}`
		r := run(t, body, []string{"zzz"})

		assert.Empty(t, r.out, "a refused read prints nothing: no table, no block, no (none)")
		require.Error(t, r.verdict)
		var ve *apierrors.ValidationError
		require.True(t, errors.As(r.verdict, &ve), "the refusal must be a validation error, got %T", r.verdict)
		assert.Equal(t, 4, apierrors.ExitCodeFor(r.verdict))
	})
}

// unmatchedAfterChangeResult is one run of a budget-rule create or update.
type unmatchedAfterChangeResult struct {
	out, errOut string
	verdict     error
}

// unmatchedAfterChangeRun runs a budget-rule create or update against a stub
// answering body, with the change wiring cmd/root.go installs, and takes the
// --fields verdict. fields nil means no --fields list at all.
func unmatchedAfterChangeRun(t *testing.T, newCmd func() *cobra.Command, args []string, body string, fields []string) unmatchedAfterChangeResult {
	t.Helper()
	srv := newPreviewStub(t, &previewRequestLog{}, http.StatusOK, body)

	var out, errOut bytes.Buffer
	// Output first, then the client, then OnChange: the method value binds the
	// Formatter that exists when it is taken.
	cmd.Output = output.NewWithWriter(&out, &errOut, false, false)
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "team-1", "", "", false)
	cmd.APIClient.OnChange = cmd.Output.MarkChanged
	if fields != nil {
		cmd.Output.SetFields(fields)
	}

	c := newCmd()
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	require.NoError(t, c.Execute())
	verdict := cmd.Output.CheckFields()
	return unmatchedAfterChangeResult{previewANSIRE.ReplaceAllString(out.String(), ""), errOut.String(), verdict}
}

// TestBudgetRuleUnmatchedFieldsAfterChangeMatchesPlainOutput proves that after
// a create or update whose --fields list matches nothing, stdout is exactly
// the plain output: the full output is shown as with no list, so an empty
// block prints no heading and no "(none)". A list that names a block still
// narrows after a change.
func TestBudgetRuleUnmatchedFieldsAfterChangeMatchesPlainOutput(t *testing.T) {
	t.Run("update --fields zzz", func(t *testing.T) {
		const body = `{"id":"r1","name":"New","enabled":true,"filters":[],"notificationChannelIds":[]}`
		args := []string{"r1", "--name", "New"}

		plain := unmatchedAfterChangeRun(t, newBudgetRulesUpdateCmd, args, body, nil)
		require.Len(t, previewTableCells(plain.out), 2, "one header row and one rule row: %q", plain.out)
		require.NoError(t, plain.verdict)

		unmatched := unmatchedAfterChangeRun(t, newBudgetRulesUpdateCmd, args, body, []string{"zzz"})
		assert.Equal(t, plain.out, unmatched.out, "the fallback is the plain output, byte for byte")
		assert.NotContains(t, unmatched.out, "(none)")
		assert.Contains(t, unmatched.errOut, `"zzz"`, "the unmatched name is named on stderr")
		assert.NoError(t, unmatched.verdict)
	})

	t.Run("create --fields zzz", func(t *testing.T) {
		const body = `{"id":"jR2kmLs","name":"Q3 OpenAI Budget","enabled":true,"filters":[],"notificationChannelIds":[]}`
		args := budgetRulesCreateBlockArgs()

		plain := unmatchedAfterChangeRun(t, newBudgetRulesCreateCmd, args, body, nil)
		require.Len(t, previewTableCells(plain.out), 2, "one header row and one rule row: %q", plain.out)
		require.NoError(t, plain.verdict)

		unmatched := unmatchedAfterChangeRun(t, newBudgetRulesCreateCmd, args, body, []string{"zzz"})
		assert.Equal(t, plain.out, unmatched.out, "the fallback is the plain output, byte for byte")
		assert.NotContains(t, unmatched.out, "(none)")
		assert.Contains(t, unmatched.errOut, `"zzz"`, "the unmatched name is named on stderr")
		assert.NoError(t, unmatched.verdict)
	})

	t.Run("update --fields filters after a change", func(t *testing.T) {
		const body = `{"id":"r1","name":"New","enabled":true,"filters":[],"notificationChannelIds":[]}`
		r := unmatchedAfterChangeRun(t, newBudgetRulesUpdateCmd, []string{"r1", "--name", "New"}, body, []string{"filters"})

		assert.Contains(t, r.out, "Filters:\n  (none)", "a selected empty block still says so after a change")
		assert.NotContains(t, r.out, "Notification channels:")
		assert.NoError(t, r.verdict)
	})
}
