package cmd

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func filterMap(dim, op, val string) map[string]interface{} {
	return map[string]interface{}{"dimension": dim, "operator": op, "value": val}
}

func inFilterMap(dim string, vals ...string) map[string]interface{} {
	values := make([]interface{}, 0, len(vals))
	for _, v := range vals {
		values = append(values, v)
	}
	return map[string]interface{}{"dimension": dim, "operator": "IN", "values": values}
}

func TestParseAnomalyFilters(t *testing.T) {
	for _, op := range []string{"IS", "IS_NOT", "CONTAINS", "STARTS_WITH", "ENDS_WITH"} {
		t.Run(op+" sends value and no values", func(t *testing.T) {
			got, err := ParseAnomalyFilters([]string{"TASK_TYPE:" + op + ":claim-review"})
			require.NoError(t, err)
			require.Len(t, got, 1)
			entry := got[0].(map[string]interface{})
			assert.Equal(t, filterMap("TASK_TYPE", op, "claim-review"), entry)
			assert.NotContains(t, entry, "values")
		})
	}

	t.Run("single-value IN sends values with one entry", func(t *testing.T) {
		got, err := ParseAnomalyFilters([]string{"TASK_TYPE:IN:a"})
		require.NoError(t, err)
		entry := got[0].(map[string]interface{})
		assert.Equal(t, inFilterMap("TASK_TYPE", "a"), entry)
		assert.NotContains(t, entry, "value")
	})

	t.Run("IN keeps the order written", func(t *testing.T) {
		got, err := ParseAnomalyFilters([]string{"TASK_TYPE:IN:b,a"})
		require.NoError(t, err)
		assert.Equal(t, []interface{}{inFilterMap("TASK_TYPE", "b", "a")}, got)
	})

	t.Run("IN entries are not trimmed", func(t *testing.T) {
		got, err := ParseAnomalyFilters([]string{"TASK_TYPE:IN: a"})
		require.NoError(t, err)
		assert.Equal(t, []interface{}{inFilterMap("TASK_TYPE", " a")}, got)
	})

	t.Run("identical filters are neither merged nor deduplicated", func(t *testing.T) {
		got, err := ParseAnomalyFilters([]string{"MODEL:IS:gpt-4o", "MODEL:IS:gpt-4o"})
		require.NoError(t, err)
		assert.Equal(t, []interface{}{
			filterMap("MODEL", "IS", "gpt-4o"),
			filterMap("MODEL", "IS", "gpt-4o"),
		}, got)
	})

	t.Run("filters keep flag order", func(t *testing.T) {
		got, err := ParseAnomalyFilters([]string{"MODEL:IS:m", "TASK_TYPE:IS:t", "AGENT:IN:x,y"})
		require.NoError(t, err)
		assert.Equal(t, []interface{}{
			filterMap("MODEL", "IS", "m"),
			filterMap("TASK_TYPE", "IS", "t"),
			inFilterMap("AGENT", "x", "y"),
		}, got)
	})
}

func TestParseAnomalyFiltersEnum(t *testing.T) {
	t.Run("dev-only ORG_UNIT is refused naming every prod dimension", func(t *testing.T) {
		_, err := ParseAnomalyFilters([]string{"ORG_UNIT:IS:x"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"ORG_UNIT:IS:x"`)
		assert.Contains(t, err.Error(), "DEPARTMENT")
		for _, d := range AnomalyFilterDimensions {
			assert.Contains(t, err.Error(), d)
		}
		assert.Len(t, AnomalyFilterDimensions, 11)
	})

	t.Run("dimension match is case-sensitive", func(t *testing.T) {
		_, err := ParseAnomalyFilters([]string{"task_type:IS:x"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must be one of")
	})

	t.Run("unknown operator is refused naming all six operators", func(t *testing.T) {
		_, err := ParseAnomalyFilters([]string{"TASK_TYPE:EQUALS:x"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"EQUALS"`)
		for _, op := range []string{"IS", "IS_NOT", "CONTAINS", "STARTS_WITH", "ENDS_WITH", "IN"} {
			assert.Contains(t, err.Error(), op)
		}
		assert.Len(t, AnomalyFilterOperators, 6)
	})
}

func TestParseAnomalyFiltersSeparators(t *testing.T) {
	t.Run("a colon in the value reaches the wire intact", func(t *testing.T) {
		got, err := ParseAnomalyFilters([]string{"MODEL:IS:a:b"})
		require.NoError(t, err)
		assert.Equal(t, []interface{}{filterMap("MODEL", "IS", "a:b")}, got)
	})

	t.Run("a comma in a non-IN value is not a list separator", func(t *testing.T) {
		got, err := ParseAnomalyFilters([]string{"AGENT:IS:x,y"})
		require.NoError(t, err)
		assert.Equal(t, []interface{}{filterMap("AGENT", "IS", "x,y")}, got)
	})
}

func TestParseAnomalyFiltersInBounds(t *testing.T) {
	values := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = "v" + strings.Repeat("x", i%3) + string(rune('a'+i%26))
		}
		return strings.Join(parts, ",")
	}

	t.Run("exactly 50 values accepted", func(t *testing.T) {
		got, err := ParseAnomalyFilters([]string{"TASK_TYPE:IN:" + values(50)})
		require.NoError(t, err)
		assert.Len(t, got[0].(map[string]interface{})["values"], 50)
	})

	t.Run("51 values refused", func(t *testing.T) {
		_, err := ParseAnomalyFilters([]string{"TASK_TYPE:IN:" + values(51)})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "50")
	})

	for name, raw := range map[string]string{
		"empty entry":            "TASK_TYPE:IN:a,,b",
		"whitespace-only entry":  "TASK_TYPE:IN:a, ,b",
		"entry with a newline":   "TASK_TYPE:IN:a,b\nc",
		"entry with a CR":        "TASK_TYPE:IN:a\r,b",
		"empty IN list":          "TASK_TYPE:IN:",
		"trailing comma in list": "TASK_TYPE:IN:a,",
	} {
		t.Run(name+" refused", func(t *testing.T) {
			_, err := ParseAnomalyFilters([]string{raw})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid --filter")
		})
	}
}

func TestParseAnomalyFiltersEmptyValue(t *testing.T) {
	t.Run("empty value refused", func(t *testing.T) {
		_, err := ParseAnomalyFilters([]string{"TASK_TYPE:IS:"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"TASK_TYPE:IS:"`)
	})

	t.Run("two-part entry refused", func(t *testing.T) {
		_, err := ParseAnomalyFilters([]string{"TASK_TYPE:IS"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "DIMENSION:OPERATOR:VALUE")
	})

	t.Run("nil input returns nil and no error", func(t *testing.T) {
		got, err := ParseAnomalyFilters(nil)
		require.NoError(t, err)
		assert.Nil(t, got)
	})
}

func TestResolveAnomalyScopeMinSampleCount(t *testing.T) {
	run := func(args ...string) ([]interface{}, error) {
		var scope AnomalyScope
		var filters []interface{}
		var resolveErr error
		c := &cobra.Command{
			Use: "probe",
			RunE: func(c *cobra.Command, _ []string) error {
				filters, resolveErr = ResolveAnomalyScope(c, scope)
				return nil
			},
		}
		AddAnomalyScopeFlags(c, &scope)
		c.SetArgs(args)
		require.NoError(t, c.Execute())
		return filters, resolveErr
	}

	for _, ok := range []string{"1", "2147483647"} {
		t.Run(ok+" accepted", func(t *testing.T) {
			_, err := run("--min-sample-count", ok)
			assert.NoError(t, err)
		})
	}

	for _, bad := range []string{"0", "-1", "2147483648"} {
		t.Run(bad+" refused", func(t *testing.T) {
			_, err := run("--min-sample-count", bad)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "between 1 and 2147483647")
		})
	}

	t.Run("an unchanged flag is not validated", func(t *testing.T) {
		filters, err := run()
		assert.NoError(t, err)
		assert.Nil(t, filters)
	})

	t.Run("filters are returned when --filter is passed", func(t *testing.T) {
		filters, err := run("--filter", "TASK_TYPE:IS:x")
		require.NoError(t, err)
		assert.Equal(t, []interface{}{filterMap("TASK_TYPE", "IS", "x")}, filters)
	})
}

func TestWarnUnscopedQualityRateWording(t *testing.T) {
	var buf bytes.Buffer
	WarnUnscopedQualityRate(&buf, "QUALITY_RATE", nil)
	out := buf.String()

	assert.Equal(t, 1, strings.Count(out, "\n"), "exactly one line")
	assert.True(t, strings.HasPrefix(out, "warning: "))
	assert.Contains(t, out, "covers every job type")
	assert.Contains(t, out, "revenium jobs types guardrail set <type>")
	assert.Contains(t, out, "0-1 rate")
	assert.Contains(t, out, "its --threshold is read as a percent (95 = 95%), not a 0-1 rate")
	assert.NotContains(t, out, "exactly as typed")
	// The removed clause offered the filter as an equivalent of guardrail set.
	assert.NotContains(t, out, "or add --filter")
}

func TestNoteQualityRateThresholdPercent(t *testing.T) {
	note := func(metric string, threshold float64) string {
		var buf bytes.Buffer
		NoteQualityRateThresholdPercent(&buf, metric, threshold)
		return buf.String()
	}

	t.Run("0.95 notes", func(t *testing.T) {
		assert.Equal(t,
			"note: a QUALITY_RATE --threshold is read as a percent: --threshold 0.95 means 0.95%, not 95%; pass 95 for 95%.\n",
			note("QUALITY_RATE", 0.95))
	})
	t.Run("1 notes", func(t *testing.T) {
		assert.Equal(t,
			"note: a QUALITY_RATE --threshold is read as a percent: --threshold 1 means 1%, not 100%; pass 100 for 100%.\n",
			note("QUALITY_RATE", 1))
	})
	t.Run("0.29 rounds the percent", func(t *testing.T) {
		out := note("QUALITY_RATE", 0.29)
		assert.Contains(t, out, "pass 29 for 29%")
		assert.NotContains(t, out, "28.99")
	})
	t.Run("0.001 notes", func(t *testing.T) {
		assert.Contains(t, note("QUALITY_RATE", 0.001), "pass 0.1 for 0.1%")
	})
	t.Run("lowercase metric notes", func(t *testing.T) {
		out := note("quality_rate", 0.5)
		assert.Equal(t, 1, strings.Count(out, "\n"), "exactly one line")
		assert.True(t, strings.HasPrefix(out, "note: a QUALITY_RATE --threshold is read as a percent"))
	})

	silent := map[string]struct {
		metric    string
		threshold float64
	}{
		"zero":         {"QUALITY_RATE", 0},
		"negative":     {"QUALITY_RATE", -0.5},
		"just above 1": {"QUALITY_RATE", 1.01},
		"percent 95":   {"QUALITY_RATE", 95},
		"NaN":          {"QUALITY_RATE", math.NaN()},
		"+Inf":         {"QUALITY_RATE", math.Inf(1)},
		"TOTAL_COST":   {"TOTAL_COST", 0.5},
		"empty metric": {"", 0.5},
	}
	for name, tc := range silent {
		t.Run(name+" silent", func(t *testing.T) {
			assert.Empty(t, note(tc.metric, tc.threshold))
		})
	}
}

func TestWarnUnscopedQualityRateAfterUpdate(t *testing.T) {
	warns := map[string]map[string]interface{}{
		"null filters":      {"id": "anom-1", "metricType": "QUALITY_RATE", "filters": nil},
		"absent filters":    {"id": "anom-1", "metricType": "QUALITY_RATE"},
		"empty filters":     {"id": "anom-1", "metricType": "QUALITY_RATE", "filters": []interface{}{}},
		"non-array filters": {"id": "anom-1", "metricType": "QUALITY_RATE", "filters": "TASK_TYPE"},
		"MODEL only":        {"id": "anom-1", "metricType": "QUALITY_RATE", "filters": []interface{}{filterMap("MODEL", "IS", "gpt-4o")}},
		"IN on MODEL":       {"id": "anom-1", "metricType": "QUALITY_RATE", "filters": []interface{}{inFilterMap("MODEL", "a", "b")}},
		"lowercase metric":  {"id": "anom-1", "metricType": "quality_rate", "filters": []interface{}{}},
	}
	for name, rule := range warns {
		t.Run(name+" warns", func(t *testing.T) {
			var buf bytes.Buffer
			WarnUnscopedQualityRateAfterUpdate(&buf, rule)
			out := buf.String()
			assert.Equal(t, 1, strings.Count(out, "\n"), "exactly one line")
			assert.True(t, strings.HasPrefix(out, `warning: rule "anom-1" `))
			assert.Contains(t, out, "covers every job type")
			assert.Contains(t, out, "does not find it")
			assert.NotContains(t, out, "no longer")
			assert.Contains(t, out, "revenium jobs types guardrail set <type>")
		})
	}

	silent := map[string]map[string]interface{}{
		"TASK_TYPE IS":      {"id": "anom-1", "metricType": "QUALITY_RATE", "filters": []interface{}{filterMap("TASK_TYPE", "IS", "x")}},
		"TASK_TYPE IN":      {"id": "anom-1", "metricType": "QUALITY_RATE", "filters": []interface{}{inFilterMap("TASK_TYPE", "a", "b")}},
		"TASK_TYPE after":   {"id": "anom-1", "metricType": "QUALITY_RATE", "filters": []interface{}{filterMap("MODEL", "IS", "m"), filterMap("TASK_TYPE", "IS", "x")}},
		"TOTAL_COST metric": {"id": "anom-1", "metricType": "TOTAL_COST", "filters": []interface{}{}},
		"absent metricType": {"id": "anom-1", "filters": []interface{}{}},
		"non-string metric": {"id": "anom-1", "metricType": 7, "filters": []interface{}{}},
		"nil rule":          nil,
	}
	for name, rule := range silent {
		t.Run(name+" silent", func(t *testing.T) {
			var buf bytes.Buffer
			WarnUnscopedQualityRateAfterUpdate(&buf, rule)
			assert.Empty(t, buf.String())
		})
	}

	t.Run("a server-controlled id cannot forge a line", func(t *testing.T) {
		var buf bytes.Buffer
		WarnUnscopedQualityRateAfterUpdate(&buf, map[string]interface{}{
			"id": "anom-1\nwarning: forged", "metricType": "QUALITY_RATE",
		})
		out := buf.String()
		assert.Equal(t, 1, strings.Count(out, "\n"), "the id's newline is escaped, not printed")
		assert.Contains(t, out, `rule "anom-1\nwarning: forged"`)
	})
}

func TestNoteUnscopedQualityRateDryRun(t *testing.T) {
	for name, filters := range map[string][]interface{}{
		"empty list": {},
		"nil":        nil,
		"MODEL only": {filterMap("MODEL", "IS", "gpt-4o")},
	} {
		t.Run(name+" notes", func(t *testing.T) {
			var buf bytes.Buffer
			NoteUnscopedQualityRateDryRun(&buf, filters)
			out := buf.String()
			assert.Equal(t, 1, strings.Count(out, "\n"), "exactly one line")
			assert.True(t, strings.HasPrefix(out, "note: "))
			assert.Contains(t, out, "if this rule's metric is QUALITY_RATE")
			assert.Contains(t, out, "every job type")
			assert.Contains(t, out, "does not find it")
			assert.NotContains(t, out, "warning:")
		})
	}

	for name, filters := range map[string][]interface{}{
		"TASK_TYPE IS": {filterMap("TASK_TYPE", "IS", "x")},
		"TASK_TYPE IN": {inFilterMap("TASK_TYPE", "a", "b")},
	} {
		t.Run(name+" silent", func(t *testing.T) {
			var buf bytes.Buffer
			NoteUnscopedQualityRateDryRun(&buf, filters)
			assert.Empty(t, buf.String())
		})
	}
}
