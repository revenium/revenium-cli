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

// guardrailDeletes returns the wire-format path of every DELETE the store saw.
func guardrailDeletes(s *guardrailStore) []string {
	var paths []string
	for _, r := range s.all() {
		if r.method == http.MethodDelete {
			paths = append(paths, r.escapedPath)
		}
	}
	return paths
}

// TestGuardrailDeleteNoRule pins D-33-02's empty case: nothing to delete is
// not an error. One lookup GET, no DELETE, the console's sentence, exit 0.
func TestGuardrailDeleteNoRule(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore()
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	assert.Len(t, store.all(), 1, "exactly one request: the list GET")
	assert.Equal(t, 0, store.count(http.MethodDelete))
	require.NoError(t, err, "stderr: %s", stderr)
	assert.Equal(t, "No quality guardrail is set for this job type.\n", stdout)
}

// TestGuardrailDeleteOneRule is the happy path: the one matching rule is
// deleted by id and the operator is told which.
func TestGuardrailDeleteOneRule(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	assert.Equal(t, []string{"/v2/api/sources/ai/anomaly/rule-1"}, guardrailDeletes(store))
	assert.Len(t, store.all(), 2, "the list GET, then the DELETE; no GET on the rule")
	require.NoError(t, err, "stderr: %s", stderr)
	assert.Equal(t, "Deleted quality guardrail rule-1 for job type claim-review.\n", stdout)
	assert.Empty(t, store.snapshot(), "the rule is gone")
}

// TestGuardrailDeleteQuiet pins --quiet: the DELETE still fires, the
// confirmation line does not print.
func TestGuardrailDeleteQuiet(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	var stdout, stderr bytes.Buffer
	cmd.APIClient = stubClient(srv.URL, "team-33")
	cmd.Output = output.NewWithWriter(&stdout, &stderr, false, true)
	err := execEconomicsSet(&stdout, &stderr, nil, "types", "guardrail", "delete", "claim-review")

	assert.Equal(t, 1, store.count(http.MethodDelete))
	require.NoError(t, err)
	assert.Empty(t, stdout.String())
}

// TestGuardrailDeleteNonTTYProceeds pins ConfirmDelete's non-terminal rung:
// without --yes, a piped stdin cannot answer a prompt, so the delete proceeds
// (the same rule every other delete command follows).
func TestGuardrailDeleteNonTTYProceeds(t *testing.T) {
	withNonTTYStdin(t)
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	_, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	assert.Equal(t, []string{"/v2/api/sources/ai/anomaly/rule-1"}, guardrailDeletes(store))
	require.NoError(t, err, "stderr: %s", stderr)
}

// TestGuardrailDeleteTTYConfirms pins T-33-22: on a terminal, without --yes,
// the operator is asked, and only "y" deletes.
func TestGuardrailDeleteTTYConfirms(t *testing.T) {
	for _, tc := range []struct {
		answer  string
		deletes int
	}{
		{"n", 0},
		{"y", 1},
	} {
		t.Run("answer "+tc.answer, func(t *testing.T) {
			withTTYStdin(t, tc.answer)
			prompt := withCapturedProcessStderr(t)
			store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
			srv := newStubServer(t, store.handler(t))

			_, _, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

			assert.Equal(t, tc.deletes, store.count(http.MethodDelete))
			require.NoError(t, err, "declining is not an error")
			assert.Contains(t, prompt(), "Delete quality guardrail rule-1?")
		})
	}
}

// TestGuardrailDeleteEscapesRuleID pins T-33-20's path half: the rule id is a
// single path segment on the wire, whatever it contains.
func TestGuardrailDeleteEscapesRuleID(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(anomalyRule("rule/1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	_, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	assert.Equal(t, []string{"/v2/api/sources/ai/anomaly/rule%2F1"}, guardrailDeletes(store))
	require.NoError(t, err, "stderr: %s", stderr)
}

// TestGuardrailDeleteTwiceIsNoOp pins D-33-02's idempotent teardown against a
// stateful store: the first run deletes, the second finds nothing, prints the
// sentence and exits 0. One DELETE in total.
func TestGuardrailDeleteTwiceIsNoOp(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	first, _, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")
	require.NoError(t, err)
	assert.Contains(t, first, "Deleted quality guardrail rule-1")

	second, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	assert.Equal(t, 1, store.count(http.MethodDelete), "one DELETE across both runs")
	require.NoError(t, err, "stderr: %s", stderr)
	assert.Equal(t, "No quality guardrail is set for this job type.\n", second)
}

// TestGuardrailDeleteAmbiguous pins D-33-04 and T-33-20: with two matching
// rules, delete refuses, names both, and deletes neither.
func TestGuardrailDeleteAmbiguous(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(
		anomalyRule("rule-b", "claim-review", nil),
		anomalyRule("rule-a", "claim-review", nil),
	)
	srv := newStubServer(t, store.handler(t))

	_, _, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	assert.Equal(t, 0, store.count(http.MethodDelete), "neither rule may be deleted")
	assert.Len(t, store.snapshot(), 2)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rule-a")
	assert.Contains(t, err.Error(), "rule-b")
}

// TestGuardrailDeleteIgnoresNonMatches pins the prohibition that delete never
// removes a rule other than the type's guardrail: near misses for this type,
// and a real guardrail for another type, all survive.
func TestGuardrailDeleteIgnoresNonMatches(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(
		anomalyRule("rule-in", "claim-review", map[string]interface{}{"filters": []interface{}{
			map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IN", "value": "claim-review"},
		}}),
		anomalyRule("rule-null", "claim-review", map[string]interface{}{"filters": nil}),
		anomalyRule("rule-other-type", "claim-intake", nil),
	)
	srv := newStubServer(t, store.handler(t))

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	assert.Equal(t, 0, store.count(http.MethodDelete))
	assert.Len(t, store.snapshot(), 3)
	require.NoError(t, err, "stderr: %s", stderr)
	assert.Equal(t, "No quality guardrail is set for this job type.\n", stdout)
}

// TestGuardrailDeleteDryRun pins D-33-16 and T-33-21: --dry-run issues no
// request at all, the lookup GET included, and says so on stderr.
func TestGuardrailDeleteDryRun(t *testing.T) {
	setRootFlag(t, "dry-run", "true")
	var counter requestCounter
	srv := newStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		counter.inc()
		assert.Fail(t, "--dry-run must not issue any request", "%s %s", r.Method, r.URL.Path)
	})

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	assert.Equal(t, 0, counter.count(), "--dry-run must not issue any request")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Dry run: delete quality guardrail")
	assert.Contains(t, stdout, "/v2/api/sources/ai/anomaly/{id?}")
	assert.Contains(t, stderr, "skipped the guardrail lookup")
}

// TestGuardrailDeleteJSON pins the --json shape for both outcomes, so a
// script can tell "deleted" from "there was nothing to delete".
func TestGuardrailDeleteJSON(t *testing.T) {
	t.Run("one rule", func(t *testing.T) {
		store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
		srv := newStubServer(t, store.handler(t))

		stdout, stderr, err := runGuardrailCmd(t, srv.URL, true, "delete", "claim-review")

		assert.Equal(t, 1, store.count(http.MethodDelete), "JSON mode does not prompt")
		require.NoError(t, err, "stderr: %s", stderr)
		var got map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
		assert.Equal(t, map[string]interface{}{"deleted": true, "id": "rule-1", "jobType": "claim-review"}, got)
	})

	t.Run("no rule", func(t *testing.T) {
		store := newGuardrailStore()
		srv := newStubServer(t, store.handler(t))

		stdout, stderr, err := runGuardrailCmd(t, srv.URL, true, "delete", "claim-review")

		assert.Equal(t, 0, store.count(http.MethodDelete))
		require.NoError(t, err, "stderr: %s", stderr)
		var got map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
		assert.Equal(t, map[string]interface{}{"deleted": false, "id": nil, "jobType": "claim-review"}, got)
	})
}

// TestGuardrailDeleteNoOpSelectsID proves the no-op document carries the same
// keys as the delete document, so the canonical --fields id selects on the
// no-op path too instead of matching nothing and exiting 4.
func TestGuardrailDeleteNoOpSelectsID(t *testing.T) {
	store := newGuardrailStore()
	srv := newStubServer(t, store.handler(t))

	var stdout, stderr bytes.Buffer
	cmd.APIClient = stubClient(srv.URL, "team-33")
	cmd.Output = output.NewWithWriter(&stdout, &stderr, true, false)
	cmd.Output.SetFields([]string{"id"})
	err := execEconomicsSet(&stdout, &stderr, nil, "types", "guardrail", "delete", "claim-review")

	require.NoError(t, err, "stderr: %s", stderr.String())
	assert.Equal(t, 0, store.count(http.MethodDelete), "there is no rule, so nothing is deleted")
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got), stdout.String())
	assert.Equal(t, map[string]interface{}{"id": nil}, got)
	assert.NoError(t, cmd.Output.CheckFields(), "--fields id must match on the no-op document")
}

// TestGuardrailDeleteNotesNearMiss pins WR-01's delete half: with only a
// near-miss, `delete` keeps D-33-02's no-op (exit 0, no DELETE, the empty-state
// sentence or deleted=false) and names the near-miss on stderr, run after run.
func TestGuardrailDeleteNotesNearMiss(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(nearMissRule("rule-n", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	for run := 1; run <= 2; run++ {
		stdout, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

		require.NoError(t, err, "run %d, stderr: %s", run, stderr)
		assert.Equal(t, 0, store.count(http.MethodDelete), "run %d", run)
		assert.Len(t, store.snapshot(), 1, "run %d: the near-miss survives", run)
		assert.Equal(t, "No quality guardrail is set for this job type.\n", stdout, "run %d", run)
		notes := linesContaining(stderr, "note: rule ")
		require.Len(t, notes, 1, "run %d: %s", run, stderr)
		assert.True(t, strings.HasPrefix(notes[0], `note: rule rule-n ("`), notes[0])
	}

	stdout, stderr, err := runGuardrailCmd(t, srv.URL, true, "delete", "claim-review")
	require.NoError(t, err, "stderr: %s", stderr)
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
	assert.Equal(t, false, got["deleted"])
	assert.Len(t, linesContaining(stderr, "note: rule rule-n "), 1, stderr)
	assert.Equal(t, 0, store.count(http.MethodDelete))
}

// TestGuardrailDeleteBesideNearMiss pins the adjacency edge for `delete`: only
// the guardrail is deleted, and the near-miss survives and is named on stderr.
func TestGuardrailDeleteBesideNearMiss(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(
		anomalyRule("rule-g", "claim-review", nil),
		nearMissRule("rule-n", "claim-review", nil),
	)
	srv := newStubServer(t, store.handler(t))

	_, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	require.NoError(t, err, "stderr: %s", stderr)
	assert.Equal(t, []string{"/v2/api/sources/ai/anomaly/rule-g"}, guardrailDeletes(store))
	rules := store.snapshot()
	require.Len(t, rules, 1)
	assert.Equal(t, "rule-n", rules[0]["id"])
	notes := linesContaining(stderr, "note: rule ")
	require.Len(t, notes, 1, stderr)
	assert.True(t, strings.HasPrefix(notes[0], "note: rule rule-n "), notes[0])
}

// TestGuardrailDeleteNotesExtraScope pins IN-03: a guardrail also scoped by
// another dimension is named as such before `delete` removes it.
func TestGuardrailDeleteNotesExtraScope(t *testing.T) {
	setRootFlag(t, "yes", "true")
	store := newGuardrailStore(extraScopeRule("rule-1", "gpt-4o"))
	srv := newStubServer(t, store.handler(t))

	_, stderr, err := runGuardrailCmd(t, srv.URL, false, "delete", "claim-review")

	require.NoError(t, err, "stderr: %s", stderr)
	assert.Contains(t, stderr, `note: this guardrail is also scoped by "MODEL IS gpt-4o"`)
	assert.Equal(t, 1, store.count(http.MethodDelete))
}
