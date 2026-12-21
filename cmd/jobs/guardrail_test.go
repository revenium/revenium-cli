package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/output"
)

// taskTypeFilter builds one filter element.
func taskTypeFilter(dimension, operator string, value interface{}) map[string]interface{} {
	return map[string]interface{}{"dimension": dimension, "operator": operator, "value": value}
}

// TestIsGuardrailFor pins D-33-04's predicate against every near-miss the
// threat register names (T-33-08): metric, operator, IN, two TASK_TYPE
// filters, case, prefix, null/absent filters and a non-string value. An
// extra non-TASK_TYPE filter must NOT prevent a match.
//
// It also pins the floor shape: a QUALITY_RATE rule scoped to the type whose
// alertType is RELATIVE_CHANGE, CUMULATIVE_USAGE, absent or non-string, or
// whose operatorType is GREATER_THAN, LESS_THAN_OR_EQUAL_TO or null, is not
// the type's guardrail.
func TestIsGuardrailFor(t *testing.T) {
	const jobType = "claim-review"
	cases := []struct {
		name      string
		overrides map[string]interface{}
		want      bool
	}{
		{"exact match", nil, true},
		{"metricType TOTAL_COST", map[string]interface{}{"metricType": "TOTAL_COST"}, false},
		{"TASK_TYPE IS_NOT type", map[string]interface{}{
			"filters": []interface{}{taskTypeFilter("TASK_TYPE", "IS_NOT", jobType)},
		}, false},
		{"TASK_TYPE IN [type]", map[string]interface{}{
			"filters": []interface{}{map[string]interface{}{
				"dimension": "TASK_TYPE", "operator": "IN", "value": nil,
				"values": []interface{}{jobType},
			}},
		}, false},
		{"two TASK_TYPE filters", map[string]interface{}{
			"filters": []interface{}{
				taskTypeFilter("TASK_TYPE", "IS", jobType),
				taskTypeFilter("TASK_TYPE", "IS", "other-type"),
			},
		}, false},
		// The matching filter LAST: a predicate that drops the
		// exactly-one count and keeps only the last filter's verdict
		// passes the ordering above and fails this one.
		{"two TASK_TYPE filters, match last", map[string]interface{}{
			"filters": []interface{}{
				taskTypeFilter("TASK_TYPE", "IS", "other-type"),
				taskTypeFilter("TASK_TYPE", "IS", jobType),
			},
		}, false},
		{"case differs: Claim-Review", map[string]interface{}{
			"filters": []interface{}{taskTypeFilter("TASK_TYPE", "IS", "Claim-Review")},
		}, false},
		{"prefix: claim", map[string]interface{}{
			"filters": []interface{}{taskTypeFilter("TASK_TYPE", "IS", "claim")},
		}, false},
		{"filters null", map[string]interface{}{"filters": nil}, false},
		{"non-string value", map[string]interface{}{
			"filters": []interface{}{taskTypeFilter("TASK_TYPE", "IS", 42.0)},
		}, false},
		{"MODEL filter plus TASK_TYPE IS type", map[string]interface{}{
			"filters": []interface{}{
				taskTypeFilter("MODEL", "IS", "gpt-4o"),
				taskTypeFilter("TASK_TYPE", "IS", jobType),
			},
		}, true},
		{"alertType RELATIVE_CHANGE", map[string]interface{}{"alertType": "RELATIVE_CHANGE"}, false},
		{"alertType CUMULATIVE_USAGE", map[string]interface{}{"alertType": "CUMULATIVE_USAGE"}, false},
		{"alertType non-string", map[string]interface{}{"alertType": 1.0}, false},
		{"operatorType GREATER_THAN", map[string]interface{}{"operatorType": "GREATER_THAN"}, false},
		{"operatorType LESS_THAN_OR_EQUAL_TO", map[string]interface{}{"operatorType": "LESS_THAN_OR_EQUAL_TO"}, false},
		{"operatorType null", map[string]interface{}{"operatorType": nil}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule := anomalyRule("rule-1", jobType, tc.overrides)
			assert.Equal(t, tc.want, isGuardrailFor(rule, jobType))
		})
	}

	t.Run("filters absent", func(t *testing.T) {
		rule := anomalyRule("rule-1", jobType, nil)
		delete(rule, "filters")
		assert.False(t, isGuardrailFor(rule, jobType))
	})

	t.Run("alertType absent", func(t *testing.T) {
		rule := anomalyRule("rule-1", jobType, nil)
		delete(rule, "alertType")
		assert.False(t, isGuardrailFor(rule, jobType))
	})
}

// nearMissRule is anomalyRule with operatorType LESS_THAN_OR_EQUAL_TO, unless
// overrides set another value: a QUALITY_RATE rule scoped to jobType alone that
// is not its guardrail.
func nearMissRule(id, jobType string, overrides map[string]interface{}) map[string]interface{} {
	merged := map[string]interface{}{"operatorType": "LESS_THAN_OR_EQUAL_TO"}
	for k, v := range overrides {
		merged[k] = v
	}
	return anomalyRule(id, jobType, merged)
}

// taskTypeIn builds a TASK_TYPE IN filter list carrying values and a null
// value.
func taskTypeIn(values interface{}) []interface{} {
	return []interface{}{map[string]interface{}{
		"dimension": "TASK_TYPE", "operator": "IN", "value": nil, "values": values,
	}}
}

// TestIsNearGuardrailFor pins the near-miss boundary: a QUALITY_RATE rule whose
// one TASK_TYPE filter names only this type (IS, or IN with exactly one value)
// and which is not the guardrail. Every "neither" case keeps a non-guardrail
// operator, so the filter is the only reason it is not a near-miss. No case is
// both a guardrail and a near-miss.
func TestIsNearGuardrailFor(t *testing.T) {
	const jobType = "claim-review"
	without := func(key string, overrides map[string]interface{}) func() map[string]interface{} {
		return func() map[string]interface{} {
			rule := anomalyRule("rule-1", jobType, overrides)
			delete(rule, key)
			return rule
		}
	}
	with := func(overrides map[string]interface{}) func() map[string]interface{} {
		return func() map[string]interface{} { return anomalyRule("rule-1", jobType, overrides) }
	}
	nearMiss := func(overrides map[string]interface{}) func() map[string]interface{} {
		return func() map[string]interface{} { return nearMissRule("rule-1", jobType, overrides) }
	}
	cases := []struct {
		name  string
		build func() map[string]interface{}
		want  bool
	}{
		{"operatorType LESS_THAN_OR_EQUAL_TO", with(map[string]interface{}{"operatorType": "LESS_THAN_OR_EQUAL_TO"}), true},
		{"operatorType GREATER_THAN", with(map[string]interface{}{"operatorType": "GREATER_THAN"}), true},
		{"operatorType null", with(map[string]interface{}{"operatorType": nil}), true},
		{"operatorType absent", without("operatorType", nil), true},
		{"operatorType non-string", with(map[string]interface{}{"operatorType": 1.0}), true},
		{"alertType RELATIVE_CHANGE", with(map[string]interface{}{"alertType": "RELATIVE_CHANGE"}), true},
		{"alertType absent", without("alertType", nil), true},
		{"alertType null", with(map[string]interface{}{"alertType": nil}), true},
		{"TASK_TYPE IN [type]", with(map[string]interface{}{"filters": taskTypeIn([]interface{}{jobType})}), true},
		{"MODEL filter plus TASK_TYPE IS type, LESS_THAN_OR_EQUAL_TO", nearMiss(map[string]interface{}{
			"filters": []interface{}{
				taskTypeFilter("MODEL", "IS", "gpt-4o"),
				taskTypeFilter("TASK_TYPE", "IS", jobType),
			},
		}), true},

		{"exact guardrail", with(nil), false},
		{"TASK_TYPE IN [type, other]", nearMiss(map[string]interface{}{
			"filters": taskTypeIn([]interface{}{jobType, "other"}),
		}), false},
		{"TASK_TYPE IN []", nearMiss(map[string]interface{}{"filters": taskTypeIn([]interface{}{})}), false},
		{"TASK_TYPE IN with null values and value type", nearMiss(map[string]interface{}{
			"filters": []interface{}{taskTypeFilter("TASK_TYPE", "IN", jobType)},
		}), false},
		{"TASK_TYPE IN [non-string]", nearMiss(map[string]interface{}{"filters": taskTypeIn([]interface{}{42.0})}), false},
		{"two TASK_TYPE filters", nearMiss(map[string]interface{}{
			"filters": []interface{}{
				taskTypeFilter("TASK_TYPE", "IS", jobType),
				taskTypeFilter("TASK_TYPE", "IS", "other-type"),
			},
		}), false},
		{"TASK_TYPE IS other-type", nearMiss(map[string]interface{}{
			"filters": []interface{}{taskTypeFilter("TASK_TYPE", "IS", "other-type")},
		}), false},
		{"TASK_TYPE IS Claim-Review", nearMiss(map[string]interface{}{
			"filters": []interface{}{taskTypeFilter("TASK_TYPE", "IS", "Claim-Review")},
		}), false},
		{"metricType TOTAL_COST, LESS_THAN_OR_EQUAL_TO", nearMiss(map[string]interface{}{"metricType": "TOTAL_COST"}), false},
		{"filters null", nearMiss(map[string]interface{}{"filters": nil}), false},
		{"filters absent", func() map[string]interface{} {
			rule := nearMissRule("rule-1", jobType, nil)
			delete(rule, "filters")
			return rule
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule := tc.build()
			assert.Equal(t, tc.want, isNearGuardrailFor(rule, jobType))
			assert.False(t, isGuardrailFor(rule, jobType) && isNearGuardrailFor(rule, jobType),
				"no rule may be both the guardrail and a near-miss")
		})
	}
}

// TestIsFloorLike pins the floor predicate clause by clause: the alert type
// must be THRESHOLD or unreadable, and the operator LESS_THAN,
// LESS_THAN_OR_EQUAL_TO or unreadable. Each clause has true and false cases,
// so negating the function or dropping either clause turns the table red.
// Every rule is a bare map holding only the keys under test: absent means the
// key is omitted, null means a nil value.
func TestIsFloorLike(t *testing.T) {
	cases := []struct {
		name string
		rule map[string]interface{}
		want bool
	}{
		{"THRESHOLD, LESS_THAN", map[string]interface{}{"alertType": "THRESHOLD", "operatorType": "LESS_THAN"}, true},
		{"THRESHOLD, LESS_THAN_OR_EQUAL_TO", map[string]interface{}{"alertType": "THRESHOLD", "operatorType": "LESS_THAN_OR_EQUAL_TO"}, true},
		{"alertType absent, LESS_THAN", map[string]interface{}{"operatorType": "LESS_THAN"}, true},
		{"alertType null, LESS_THAN", map[string]interface{}{"alertType": nil, "operatorType": "LESS_THAN"}, true},
		{"THRESHOLD, operatorType absent", map[string]interface{}{"alertType": "THRESHOLD"}, true},
		{"THRESHOLD, operatorType null", map[string]interface{}{"alertType": "THRESHOLD", "operatorType": nil}, true},
		{"THRESHOLD, operatorType non-string", map[string]interface{}{"alertType": "THRESHOLD", "operatorType": 1.0}, true},
		{"both absent", map[string]interface{}{}, true},

		{"THRESHOLD, GREATER_THAN", map[string]interface{}{"alertType": "THRESHOLD", "operatorType": "GREATER_THAN"}, false},
		{"THRESHOLD, GREATER_THAN_OR_EQUAL_TO", map[string]interface{}{"alertType": "THRESHOLD", "operatorType": "GREATER_THAN_OR_EQUAL_TO"}, false},
		{"THRESHOLD, DECREASES_BY", map[string]interface{}{"alertType": "THRESHOLD", "operatorType": "DECREASES_BY"}, false},
		{"THRESHOLD, PERCENT_DECREASE", map[string]interface{}{"alertType": "THRESHOLD", "operatorType": "PERCENT_DECREASE"}, false},
		{"RELATIVE_CHANGE, LESS_THAN", map[string]interface{}{"alertType": "RELATIVE_CHANGE", "operatorType": "LESS_THAN"}, false},
		{"CUMULATIVE_USAGE, LESS_THAN", map[string]interface{}{"alertType": "CUMULATIVE_USAGE", "operatorType": "LESS_THAN"}, false},
		{"CUMULATIVE_USAGE, LESS_THAN_OR_EQUAL_TO", map[string]interface{}{"alertType": "CUMULATIVE_USAGE", "operatorType": "LESS_THAN_OR_EQUAL_TO"}, false},
		{"RELATIVE_CHANGE, operatorType absent", map[string]interface{}{"alertType": "RELATIVE_CHANGE"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isFloorLike(tc.rule))
		})
	}
}

// TestFindGuardrailsReturnsNearMisses pins the one-GET partition: the guardrail
// lands in matches, the near-misses in nearMisses sorted by id whatever order
// the server returned them, and an unrelated rule in neither.
func TestFindGuardrailsReturnsNearMisses(t *testing.T) {
	stub := &guardrailStub{}
	srv := newStubServer(t, stub.handler(t, []string{
		pagedAnomalies(0, 1,
			anomalyRule("rule-g", "claim-review", nil),
			nearMissRule("rule-n2", "claim-review", nil),
			nearMissRule("rule-n1", "claim-review", nil),
			anomalyRule("rule-cost", "claim-review", map[string]interface{}{"metricType": "TOTAL_COST"})),
	}, nil))

	var buf bytes.Buffer
	cmd.APIClient = stubClient(srv.URL, "team-33")
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	matches, nearMisses, err := findGuardrails(context.Background(), "claim-review")
	require.NoError(t, err)

	ids := func(rules []map[string]interface{}) []string {
		out := []string{}
		for _, r := range rules {
			out = append(out, str(r, "id"))
		}
		return out
	}
	assert.Equal(t, []string{"rule-g"}, ids(matches))
	assert.Equal(t, []string{"rule-n1", "rule-n2"}, ids(nearMisses))
	assert.Len(t, stub.all(), 1, "exactly one GET")
}

// TestGuardrailHelpNamesNearMissRefusal pins the help sentences that tell the
// operator other QUALITY_RATE rules on the type are reported and never
// changed, and that only a floor among them blocks a create, unless the
// override is passed.
func TestGuardrailHelpNamesNearMissRefusal(t *testing.T) {
	parent, _, err := Cmd.Find([]string{"types", "guardrail"})
	require.NoError(t, err)
	long := strings.Join(strings.Fields(parent.Long), " ")
	assert.Contains(t, long,
		"Any other QUALITY_RATE rule scoped to the type alone is reported on stderr and never changed.")
	assert.Contains(t, long,
		"'set' refuses to add a guardrail beside one that is also a floor (alert type THRESHOLD with operator LESS_THAN or LESS_THAN_OR_EQUAL_TO) unless --allow-other-quality-rules is passed, and adds it beside any other.")
}

// removedConsoleParityClause is the wording the parent help used to carry,
// equating the CLI's rule with what the console's Edit Job Type dialog shows.
// A live check contradicted it, so it must never come back.
const removedConsoleParityClause = "filter: the same rule the console's Edit Job Type dialog shows."

// The five console sentences the parent help may carry. Exactly one is true
// for the evidence gathered so far: neither direction between the console's
// Edit Job Type dialog and these commands has been observed, so the help says
// the relationship is not yet confirmed. The other four state a parity, a
// single direction, or a storage mismatch that nobody observed, and none of
// them may appear.
const (
	consoleSentenceParity          = "A guardrail set here appears in the console's Edit Job Type dialog, and one set in that dialog is found here."
	consoleSentenceConsoleToCLI    = "A guardrail set in the console's Edit Job Type dialog is found here; the dialog may not show one set here."
	consoleSentenceCLIToConsole    = "A guardrail set here appears in the console's Edit Job Type dialog; one set in that dialog may not be found here."
	consoleSentenceStoredElsewhere = "A guardrail set in the console's Edit Job Type dialog is not stored as an anomaly rule these commands read, so they do not find it; the dialog may not show one set here."
	consoleSentenceUnconfirmed     = "Whether the console's Edit Job Type dialog shows a guardrail set here, and whether these commands find one set there, is not yet confirmed."
)

// TestGuardrailHelpConsoleStatement pins the parent help: it names the exact
// shape these commands manage, carries the one console sentence the evidence
// supports, and carries none of the others or the removed parity clause.
// Whitespace is collapsed first so a line wrap inside a phrase cannot break
// the pin.
func TestGuardrailHelpConsoleStatement(t *testing.T) {
	parent, _, err := Cmd.Find([]string{"types", "guardrail"})
	require.NoError(t, err)
	long := strings.Join(strings.Fields(parent.Long), " ")

	assert.Contains(t, long, consoleSentenceUnconfirmed)
	for _, want := range []string{"QUALITY_RATE", "THRESHOLD", "LESS_THAN", "`TASK_TYPE IS <type>`"} {
		assert.Contains(t, long, want)
	}
	for _, other := range []string{
		consoleSentenceParity,
		consoleSentenceConsoleToCLI,
		consoleSentenceCLIToConsole,
		consoleSentenceStoredElsewhere,
	} {
		assert.NotContains(t, long, other)
	}
	removed := strings.Join(strings.Fields(removedConsoleParityClause), " ")
	assert.NotContains(t, long, removed)
	assert.NotContains(t, long, "the same rule the console")
}

// TestFindGuardrailsPaginates pins the cross-page lookup: a match that only
// exists on the second page is found, through exactly two GETs.
func TestFindGuardrailsPaginates(t *testing.T) {
	stub := &guardrailStub{}
	other := anomalyRule("rule-cost", "claim-review", map[string]interface{}{"metricType": "TOTAL_COST"})
	match := anomalyRule("rule-match", "claim-review", nil)
	srv := newStubServer(t, stub.handler(t, []string{
		pagedAnomalies(0, 2, other),
		pagedAnomalies(1, 2, match),
	}, nil))

	var buf bytes.Buffer
	cmd.APIClient = stubClient(srv.URL, "team-33")
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	found, _, err := findGuardrails(context.Background(), "claim-review")
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "rule-match", found[0]["id"])

	reqs := stub.all()
	require.Len(t, reqs, 2, "exactly two GETs, one per page")
	for i, r := range reqs {
		assert.Equal(t, http.MethodGet, r.method)
		assert.Equal(t, "100", r.query["size"], "request %d", i)
		assert.Equal(t, "team-33", r.query["teamId"], "request %d", i)
	}
	assert.Equal(t, "0", reqs[0].query["page"])
	assert.Equal(t, "1", reqs[1].query["page"])
}

// TestFindGuardrailsSortsByID pins deterministic ordering: matches served as
// rule-b, rule-a come back as rule-a, rule-b.
func TestFindGuardrailsSortsByID(t *testing.T) {
	stub := &guardrailStub{}
	srv := newStubServer(t, stub.handler(t, []string{
		pagedAnomalies(0, 1,
			anomalyRule("rule-b", "claim-review", nil),
			anomalyRule("rule-a", "claim-review", nil)),
	}, nil))

	var buf bytes.Buffer
	cmd.APIClient = stubClient(srv.URL, "team-33")
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	found, _, err := findGuardrails(context.Background(), "claim-review")
	require.NoError(t, err)
	require.Len(t, found, 2)
	assert.Equal(t, "rule-a", found[0]["id"])
	assert.Equal(t, "rule-b", found[1]["id"])
}

// TestThresholdConversion pins the precision edge independently of which
// unit is decided: both modes are called with an explicit argument.
// The serialized form is compared through json.Marshal, because that is what
// the server stores — 0.29*100 is 28.999999999999996 unrounded.
func TestThresholdConversion(t *testing.T) {
	toPercent := []struct {
		rate float64
		want string
	}{
		{0.07, "7"},
		{0.29, "29"},
		{0.57, "57"},
		{0.95, "95"},
		{0.955, "95.5"},
		{0, "0"},
		{1, "100"},
	}
	for _, tc := range toPercent {
		b, err := json.Marshal(toServerThreshold(tc.rate, true))
		require.NoError(t, err)
		assert.Equal(t, tc.want, string(b), "percent mode, rate %v", tc.rate)
	}

	assert.Equal(t, 0.29, fromServerThreshold(28.999999999999996, true))
	assert.Equal(t, 0.955, fromServerThreshold(95.5, true))

	for _, v := range []float64{0, 0.07, 0.29, 0.955, 1} {
		assert.Equal(t, v, toServerThreshold(v, false), "rate mode sends the rate unchanged")
		assert.Equal(t, v, fromServerThreshold(v, false), "rate mode reads the rate unchanged")
	}
}

// TestFormatMinQuality pins the table's two-form rendering.
func TestFormatMinQuality(t *testing.T) {
	rule := anomalyRule("rule-1", "claim-review", map[string]interface{}{"threshold": rateToThreshold(0.95)})
	assert.Equal(t, "0.95 (95%)", formatMinQuality(rule))

	delete(rule, "threshold")
	assert.Equal(t, undeclared, formatMinQuality(rule))
}

// TestGuardrailRowsNumericCells pins that a count at the int32 ceiling renders
// without an exponent and that null renders as the em dash.
func TestGuardrailRowsNumericCells(t *testing.T) {
	const minSamplesCol = 2
	rule := anomalyRule("rule-1", "claim-review", map[string]interface{}{"minSampleCount": float64(2147483647)})
	rows := guardrailRows(rule)
	require.Len(t, rows, 1)
	require.Len(t, rows[0], len(guardrailTableDef.Headers))
	assert.Equal(t, "2147483647", rows[0][minSamplesCol])

	rule["minSampleCount"] = nil
	assert.Equal(t, undeclared, guardrailRows(rule)[0][minSamplesCol])
}

// TestGuardrailThresholdUnitIsRecordedDecision is the ONLY test that reads the
// unit constant directly. It pins the operator's decision: the threshold is
// sent as a percent, with no isPercentage key.
//
// The evidence behind it: on 2026-11-04, on a test tenant, a QUALITY_RATE
// floor rule with threshold 50 and no isPercentage stayed quiet at a quality
// rate of 0.9 and fired at 0.2, and a rule with threshold 0.5 never fired. No
// guardrail created in the console's Edit Job Type dialog has been read back,
// so nothing from the console confirms or contradicts it. The operator decided
// the unit from the firing behavior.
//
// Flipping the constant without first changing the recorded unit decision
// turns this test red.
func TestGuardrailThresholdUnitIsRecordedDecision(t *testing.T) {
	assert.True(t, guardrailThresholdIsPercent,
		"the recorded unit decision is percent with isPercentage omitted; change the recorded unit decision first")
}
