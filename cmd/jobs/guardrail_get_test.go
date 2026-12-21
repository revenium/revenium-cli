package jobs

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/output"
)

// runGuardrailCmd points the client at srvURL with a team and runs
// `jobs types guardrail <args...>`, capturing stdout and stderr separately.
//
// stdout is one buffer shared by the formatter and cobra's OutOrStdout, so the
// whole of what an operator sees on stdout is asserted, from either writer.
func runGuardrailCmd(t *testing.T, srvURL string, jsonMode bool, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.APIClient = stubClient(srvURL, "team-33")
	cmd.Output = output.NewWithWriter(&stdout, &stderr, jsonMode, false)
	err := execEconomicsSet(&stdout, &stderr, nil, append([]string{"types", "guardrail"}, args...)...)
	return stdout.String(), stderr.String(), err
}

// TestGuardrailGetEmpty pins SC2's empty state: no matching rule prints the
// console's own sentence and nothing else, and exits 0.
func TestGuardrailGetEmpty(t *testing.T) {
	store := newGuardrailStore()
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	assert.Len(t, store.all(), 1, "one lookup GET and nothing else")
	require.NoError(t, err, "stderr: %s", stderr)
	assert.Equal(t, "No quality guardrail is set for this job type.\n", stdout)
}

// TestGuardrailGetEmptyJSON pins the JSON empty state: `null`, not `{}` or
// `[]`, so a script can tell "no guardrail" from "a guardrail with no fields".
func TestGuardrailGetEmptyJSON(t *testing.T) {
	store := newGuardrailStore()
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, true, "get", "claim-review")

	assert.Len(t, store.all(), 1)
	require.NoError(t, err, "stderr: %s", stderr)
	assert.Equal(t, "null\n", stdout)
}

// TestGuardrailGetShowsRule pins SC2's table: id, threshold in the D-33-05
// form, sample floor, period, enabled state and notify address.
func TestGuardrailGetShowsRule(t *testing.T) {
	rule := anomalyRule("rule-1", "claim-review", map[string]interface{}{
		"threshold":             rateToThreshold(0.9),
		"notificationAddresses": []interface{}{"ops@example.com"},
	})
	store := newGuardrailStore(rule)
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	assert.Len(t, store.all(), 1, "the list item is rendered as is: no second GET on the rule")
	require.NoError(t, err, "stderr: %s", stderr)
	// Asserted through formatMinQuality, so the test holds whichever unit
	// guardrailThresholdIsPercent records.
	assert.Contains(t, stdout, formatMinQuality(jsonRoundTrip(rule)))
	assert.Contains(t, stdout, "0.9 (90%)")
	for _, want := range []string{"rule-1", "30", "ONE_HOUR", "enabled", "ops@example.com"} {
		assert.Contains(t, stdout, want)
	}
	assert.NotContains(t, stdout, "No quality guardrail is set")
}

// TestGuardrailGetShowsDisabled pins the other half of the Status cell.
func TestGuardrailGetShowsDisabled(t *testing.T) {
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", map[string]interface{}{"enabled": false}))
	srv := newStubServer(t, store.handler(t))

	stdout, _, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	require.NoError(t, err)
	assert.Contains(t, stdout, "disabled")
}

// TestGuardrailGetJSONVerbatim pins SC2's `--json emits the server's anomaly
// resource verbatim`: the list item served comes back key for key, read-only
// keys and links included.
func TestGuardrailGetJSONVerbatim(t *testing.T) {
	rule := anomalyRule("rule-1", "claim-review", map[string]interface{}{
		"firingState": "NOT_FIRING",
	})
	store := newGuardrailStore(rule)
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, true, "get", "claim-review")
	require.NoError(t, err, "stderr: %s", stderr)

	var got map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
	assert.Equal(t, store.snapshot()[0], got)
	for _, key := range []string{"_links", "filters", "minSampleCount", "firingState"} {
		assert.Contains(t, got, key)
	}
}

// TestGuardrailGetAmbiguous pins D-33-04 for `get`: two matching rules refuse,
// naming both, and print no table.
func TestGuardrailGetAmbiguous(t *testing.T) {
	store := newGuardrailStore(
		anomalyRule("rule-b", "claim-review", nil),
		anomalyRule("rule-a", "claim-review", nil),
	)
	srv := newStubServer(t, store.handler(t))

	stdout, _, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	assert.Len(t, store.all(), 1, "only the lookup GET")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rule-a")
	assert.Contains(t, err.Error(), "rule-b")
	// Not assert.Empty: in this test binary jobs.Cmd has no root, so the
	// root's SilenceUsage is absent and cobra prints usage to stdout on any
	// error. The table's header is what must not appear.
	assert.NotContains(t, stdout, "Min Quality", "a refusal prints no table")
}

// TestGuardrailGetIgnoresNonMatches pins the predicate's adjacency edges
// through `get`: near misses read as "no guardrail", and a null filters array
// does not panic.
func TestGuardrailGetIgnoresNonMatches(t *testing.T) {
	filter := func(op, value string) map[string]interface{} {
		return map[string]interface{}{"filters": []interface{}{
			map[string]interface{}{"dimension": "TASK_TYPE", "operator": op, "value": value},
		}}
	}
	store := newGuardrailStore(
		anomalyRule("rule-in", "claim-review", filter("IN", "claim-review")),
		anomalyRule("rule-is-not", "claim-review", filter("IS_NOT", "claim-review")),
		anomalyRule("rule-case", "claim-review", filter("IS", "Claim-Review")),
		anomalyRule("rule-null", "claim-review", map[string]interface{}{"filters": nil}),
		anomalyRule("rule-other-metric", "claim-review", map[string]interface{}{"metricType": "TOTAL_COST"}),
	)
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	require.NoError(t, err, "stderr: %s", stderr)
	assert.Equal(t, "No quality guardrail is set for this job type.\n", stdout)
	assert.Equal(t, 0, store.count(http.MethodPost)+store.count(http.MethodPut)+store.count(http.MethodDelete))
}

// extraScopeRule is claim-review's guardrail with a MODEL filter ahead of its
// TASK_TYPE filter, so it alerts on fewer jobs than the whole type.
func extraScopeRule(id, model string) map[string]interface{} {
	return anomalyRule(id, "claim-review", map[string]interface{}{
		"filters": []interface{}{
			map[string]interface{}{"dimension": "MODEL", "operator": "IS", "value": model, "values": nil},
			map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review", "values": nil},
		},
	})
}

// linesContaining returns every line of s that contains sub.
func linesContaining(s, sub string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, sub) {
			out = append(out, line)
		}
	}
	return out
}

const extraScopeNote = `note: this guardrail is also scoped by "MODEL IS gpt-4o", so it alerts only on claim-review jobs that also match that scope.`

// TestGuardrailGetNotesExtraScope pins WR-02 for `get`: a guardrail that also
// filters on another dimension is shown with one stderr note naming that
// scope, and stdout is unchanged in both output modes.
func TestGuardrailGetNotesExtraScope(t *testing.T) {
	t.Run("text", func(t *testing.T) {
		store := newGuardrailStore(extraScopeRule("rule-1", "gpt-4o"))
		srv := newStubServer(t, store.handler(t))

		stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

		require.NoError(t, err, "stderr: %s", stderr)
		assert.Len(t, store.all(), 1, "the note issues no request")
		assert.Contains(t, stdout, "rule-1", "the usual table is on stdout")
		assert.NotContains(t, stdout, "also scoped by", "the note is never on stdout")
		assert.Equal(t, []string{extraScopeNote}, linesContaining(stderr, "also scoped by"))
	})

	t.Run("json", func(t *testing.T) {
		store := newGuardrailStore(extraScopeRule("rule-1", "gpt-4o"))
		srv := newStubServer(t, store.handler(t))

		stdout, stderr, err := runGuardrailCmd(t, srv.URL, true, "get", "claim-review")

		require.NoError(t, err, "stderr: %s", stderr)
		var got map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
		assert.Equal(t, store.snapshot()[0], got, "--json stays the rule verbatim")
		assert.Equal(t, []string{extraScopeNote}, linesContaining(stderr, "also scoped by"))
	})
}

// TestGuardrailGetNoNoteForTaskTypeOnly pins the quiet case: a guardrail
// scoped by TASK_TYPE alone prints no extra-scope note.
func TestGuardrailGetNoNoteForTaskTypeOnly(t *testing.T) {
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	require.NoError(t, err, "stderr: %s", stderr)
	assert.Contains(t, stdout, "rule-1")
	assert.NotContains(t, stderr, "also scoped by")
}

// TestGuardrailGetExtraScopeEscapes pins T-33-47: a console-edited filter value
// holding a newline or an ESC byte cannot forge a stderr line or reach the
// terminal raw, because the scope is %q-quoted.
func TestGuardrailGetExtraScopeEscapes(t *testing.T) {
	store := newGuardrailStore(extraScopeRule("rule-1", "gpt\nforged line\x1b[31m"))
	srv := newStubServer(t, store.handler(t))

	_, stderr, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	require.NoError(t, err, "stderr: %s", stderr)
	notes := linesContaining(stderr, "also scoped by")
	require.Len(t, notes, 1, "the note stays on one line")
	assert.Contains(t, notes[0], `"MODEL IS gpt\nforged line\x1b[31m"`)
	for _, line := range strings.Split(stderr, "\n") {
		assert.False(t, strings.HasPrefix(line, "forged"), "no forged line: %q", line)
	}
	assert.NotContains(t, stderr, "\x1b", "no raw ESC byte")
}

// stderrLines splits s into its newline-terminated lines, failing the test
// when s does not end in a newline.
func stderrLines(t *testing.T, s string) []string {
	t.Helper()
	if s == "" {
		return nil
	}
	require.True(t, strings.HasSuffix(s, "\n"), "stderr must end in a newline: %q", s)
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// nearMissNote is the start of the stderr note `get` prints for
// nearMissRule("rule-n", "claim-review", nil).
const nearMissNote = `note: rule rule-n ("Quality guardrail: claim-review") is a QUALITY_RATE rule scoped to job type claim-review alone, with alert type "THRESHOLD", operator "LESS_THAN_OR_EQUAL_TO", filters "TASK_TYPE IS claim-review"`

// TestGuardrailGetNotesNearMiss pins WR-01's get half: with only a near-miss,
// `get` keeps the empty state on stdout in both modes and names the near-miss
// in one stderr note, from the one list GET.
func TestGuardrailGetNotesNearMiss(t *testing.T) {
	for _, tc := range []struct {
		name     string
		jsonMode bool
		stdout   string
	}{
		{"text", false, "No quality guardrail is set for this job type.\n"},
		{"json", true, "null\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newGuardrailStore(nearMissRule("rule-n", "claim-review", nil))
			srv := newStubServer(t, store.handler(t))

			stdout, stderr, err := runGuardrailCmd(t, srv.URL, tc.jsonMode, "get", "claim-review")

			require.NoError(t, err, "stderr: %s", stderr)
			assert.Len(t, store.all(), 1, "only the list GET")
			assert.Equal(t, tc.stdout, stdout)
			lines := stderrLines(t, stderr)
			require.Len(t, lines, 1, stderr)
			assert.True(t, strings.HasPrefix(lines[0], nearMissNote), lines[0])
		})
	}
}

// TestGuardrailGetShowsRuleBesideNearMiss pins the adjacency edge for `get`:
// the guardrail is rendered and the near-miss beside it is named on stderr.
func TestGuardrailGetShowsRuleBesideNearMiss(t *testing.T) {
	store := newGuardrailStore(
		anomalyRule("rule-g", "claim-review", nil),
		nearMissRule("rule-n", "claim-review", nil),
	)
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	require.NoError(t, err, "stderr: %s", stderr)
	assert.Contains(t, stdout, "rule-g")
	assert.NotContains(t, stdout, "rule-n")
	notes := linesContaining(stderr, "note: rule ")
	require.Len(t, notes, 1, stderr)
	assert.True(t, strings.HasPrefix(notes[0], "note: rule rule-n "), notes[0])
	assert.Empty(t, linesContaining(stderr, "rule-g"), "no note names the guardrail")
}

// TestGuardrailNearMissNoteEscapes pins T-33-69: a near-miss name holding a
// newline, or an id holding an ESC byte, cannot forge a stderr line or reach
// the terminal raw.
func TestGuardrailNearMissNoteEscapes(t *testing.T) {
	store := newGuardrailStore(
		nearMissRule("rule-a", "claim-review", map[string]interface{}{"name": "evil\nnote: forged"}),
		nearMissRule("rule-\x1b[2Jz", "claim-review", nil),
	)
	srv := newStubServer(t, store.handler(t))

	_, stderr, err := runGuardrailCmd(t, srv.URL, false, "get", "claim-review")

	require.NoError(t, err, "stderr: %s", stderr)
	lines := stderrLines(t, stderr)
	require.Len(t, lines, 2, stderr)
	for _, line := range lines {
		assert.True(t, strings.HasPrefix(line, "note: rule "), line)
	}
	assert.Len(t, linesContaining(stderr, `"evil\nnote: forged"`), 1)
	assert.Len(t, linesContaining(stderr, `"rule-\x1b[2Jz"`), 1)
	assert.NotContains(t, stderr, "\x1b", "no raw ESC byte")
}
