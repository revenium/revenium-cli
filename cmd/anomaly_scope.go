package cmd

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// AnomalyFilterDimensions is the closed set of filter dimensions an anomaly
// rule accepts, copied verbatim and in order from the prod 2.24.0 spec
// (AIAnomalyFilter_Write.properties.dimension.enum).
//
// The dev 2.20.0-SNAPSHOT spec carries ORG_UNIT where prod has DEPARTMENT. It
// is deliberately absent here: the CLI validates against prod (D-33-11), and
// accepting a dev-only value would let a rule through locally that the
// production server rejects.
var AnomalyFilterDimensions = []string{
	"ORGANIZATION",
	"CREDENTIAL",
	"PRODUCT",
	"MODEL",
	"PROVIDER",
	"AGENT",
	"SUBSCRIBER",
	"TASK_TYPE",
	"WORKSPACE",
	"API_KEY",
	"DEPARTMENT",
}

// AnomalyFilterOperators is the closed set of filter operators from the prod
// 2.24.0 spec (AIAnomalyFilter_Write.properties.operator.enum). IN takes a list
// in `values`; every other operator takes a single `value`.
var AnomalyFilterOperators = []string{
	"IS",
	"IS_NOT",
	"CONTAINS",
	"STARTS_WITH",
	"ENDS_WITH",
	"IN",
}

// AnomalyFilterMaxValues is the spec's ceiling on the entries of an IN
// filter's `values` list ("At most 50 entries, no blanks, no line breaks").
const AnomalyFilterMaxValues = 50

// AnomalyScope holds the scope flag values bound to a command by
// AddAnomalyScopeFlags (and, on update only, AddAnomalyClearFiltersFlag).
// Zero values mean the flag was not passed; ApplyAnomalyScope consults
// c.Flags().Changed(...) to tell "not passed" from "passed as zero".
type AnomalyScope struct {
	Filters        []string
	ClearFilters   bool
	MinSampleCount int
}

// AddAnomalyScopeFlags registers --filter and --min-sample-count on c, binding
// their values into v.
//
// --filter is a StringArray, never the comma-splitting slice type: a value
// such as AGENT:IS:x,y must reach the parser as one entry, and only the IN
// operator gives a comma meaning (D-33-10).
func AddAnomalyScopeFlags(c *cobra.Command, v *AnomalyScope) {
	c.Flags().StringArrayVar(&v.Filters, "filter", nil,
		"Repeatable DIMENSION:OPERATOR:VALUE filter, e.g. TASK_TYPE:IS:claim-review. IN takes a comma list: TASK_TYPE:IN:a,b. Dimensions: "+
			strings.Join(AnomalyFilterDimensions, ", ")+". Operators: "+
			strings.Join(AnomalyFilterOperators, ", ")+".")
	c.Flags().IntVar(&v.MinSampleCount, "min-sample-count", 0,
		"Minimum scored quality facts before a QUALITY_RATE rule can fire (1-2147483647); omitted, the server applies a one-sample floor")
}

// AddAnomalyClearFiltersFlag registers --clear-filters on c and makes it
// mutually exclusive with --filter. Only anomalies update calls it: on create
// there is nothing to clear.
func AddAnomalyClearFiltersFlag(c *cobra.Command, v *AnomalyScope) {
	c.Flags().BoolVar(&v.ClearFilters, "clear-filters", false, "Remove every filter from the rule")
	c.MarkFlagsMutuallyExclusive("filter", "clear-filters")
}

// ParseAnomalyFilters converts raw --filter values into the on-wire filter
// objects, validating dimension and operator against the prod 2.24.0 enums
// before any request is built (D-33-10, D-33-11).
//
// Each value is split on its first two colons only, so a value may itself
// contain colons. Operator IN splits the value on commas into `values` and
// sends no `value`; every other operator sends `value` and no `values`.
// Entries are kept verbatim and in flag order: nothing is trimmed, sorted or
// deduplicated.
func ParseAnomalyFilters(raw []string) ([]interface{}, error) {
	if raw == nil {
		return nil, nil
	}
	out := make([]interface{}, 0, len(raw))
	for _, s := range raw {
		parts := strings.SplitN(s, ":", 3)
		if len(parts) < 3 {
			return nil, fmt.Errorf("invalid --filter %q: expected DIMENSION:OPERATOR:VALUE (e.g. TASK_TYPE:IS:claim-review)", s)
		}
		dim, op, val := parts[0], parts[1], parts[2]
		if !containsString(AnomalyFilterDimensions, dim) {
			return nil, fmt.Errorf("invalid --filter %q: dimension %q must be one of %s",
				s, dim, strings.Join(AnomalyFilterDimensions, ", "))
		}
		if !containsString(AnomalyFilterOperators, op) {
			return nil, fmt.Errorf("invalid --filter %q: operator %q must be one of %s",
				s, op, strings.Join(AnomalyFilterOperators, ", "))
		}

		if op == "IN" {
			entries := strings.Split(val, ",")
			if len(entries) > AnomalyFilterMaxValues {
				return nil, fmt.Errorf("invalid --filter %q: IN takes at most %d values, got %d",
					s, AnomalyFilterMaxValues, len(entries))
			}
			values := make([]interface{}, 0, len(entries))
			for _, e := range entries {
				if strings.TrimSpace(e) == "" {
					return nil, fmt.Errorf("invalid --filter %q: IN values must not be empty or blank", s)
				}
				if strings.ContainsAny(e, "\n\r") {
					return nil, fmt.Errorf("invalid --filter %q: IN values must not contain line breaks", s)
				}
				values = append(values, e)
			}
			out = append(out, map[string]interface{}{
				"dimension": dim,
				"operator":  op,
				"values":    values,
			})
			continue
		}

		if val == "" {
			return nil, fmt.Errorf("invalid --filter %q: value must not be empty", s)
		}
		out = append(out, map[string]interface{}{
			"dimension": dim,
			"operator":  op,
			"value":     val,
		})
	}
	return out, nil
}

// ResolveAnomalyScope validates the scope flags passed on c and returns the
// parsed filters (nil when --filter was not passed). Callers invoke it as the
// first statement of RunE, so a bad scope is refused before the dry-run
// branch and before any request.
func ResolveAnomalyScope(c *cobra.Command, v AnomalyScope) ([]interface{}, error) {
	var filters []interface{}
	if c.Flags().Changed("filter") {
		parsed, err := ParseAnomalyFilters(v.Filters)
		if err != nil {
			return nil, err
		}
		filters = parsed
	}
	if c.Flags().Changed("min-sample-count") {
		// The schema declares minSampleCount as int32.
		if v.MinSampleCount < 1 || v.MinSampleCount > math.MaxInt32 {
			return nil, fmt.Errorf("invalid --min-sample-count %d: must be between 1 and 2147483647", v.MinSampleCount)
		}
	}
	return filters, nil
}

// ApplyAnomalyScope sets the scope keys on body, but only for the flags that
// were explicitly passed on c. Flags left at their default are omitted from
// body entirely.
//
// It RECEIVES the caller's map and mutates it with string-literal keys. It must
// never become a function that builds and returns a body map:
// tools/coverage-audit (fields.go registerHelpers / collectBody) attributes a
// helper's keys to an endpoint only when the helper takes the body map as a
// parameter and assigns into it. A returning builder would contribute zero
// keys with no error, and the drift report would list filters and
// minSampleCount as gaps the CLI in fact sends.
func ApplyAnomalyScope(c *cobra.Command, body map[string]interface{}, v AnomalyScope, filters []interface{}) {
	if c.Flags().Changed("filter") {
		body["filters"] = filters
	}
	if c.Flags().Changed("clear-filters") && v.ClearFilters {
		body["filters"] = []interface{}{}
	}
	if c.Flags().Changed("min-sample-count") {
		body["minSampleCount"] = v.MinSampleCount
	}
}

// WarnUnscopedQualityRate writes one warning line to w when metricType is
// QUALITY_RATE and no filter scopes the rule by TASK_TYPE (D-33-13, SC4).
//
// It warns and never refuses: a tenant-wide quality floor is legitimate. It
// writes unconditionally, including under --quiet and --json, because stderr is
// never parsed as the JSON document and a tenant-wide rule created silently is
// exactly the gap SC4 names. Callers pass c.ErrOrStderr() and call it before
// the dry-run branch, so the warning also precedes a preview.
//
// The line states the threshold unit as observed on the live platform: an
// unflagged QUALITY_RATE rule with threshold 50 stayed quiet at a 0.9 quality
// rate and fired at 0.2, so the platform reads the threshold as a percent.
func WarnUnscopedQualityRate(w io.Writer, metricType string, filters []interface{}) {
	if !strings.EqualFold(metricType, "QUALITY_RATE") {
		return
	}
	if hasTaskTypeFilter(filters) {
		return
	}
	fmt.Fprintln(w, "warning: --metric-type QUALITY_RATE with no TASK_TYPE filter creates a rule that covers every job type. To guard one job type, use 'revenium jobs types guardrail set <type>', which takes --min-quality as a 0-1 rate. Scoping this rule with --filter TASK_TYPE:IS:<type> also limits it to one job type, but its --threshold is read as a percent (95 = 95%), not a 0-1 rate.")
}

// NoteQualityRateThresholdPercent writes one note line to w when metricType is
// QUALITY_RATE (any case) and threshold lies in (0, 1], the range where a value
// typed as a 0-1 rate would be read as a sub-1% percent. The note names the
// percent the value means and the number to pass instead. Zero, negatives,
// values above 1, NaN and infinities stay silent.
//
// It never refuses, never changes the body and makes no request: threshold is
// still sent as typed. Like WarnUnscopedQualityRate it writes under --json and
// --quiet, because stderr is never parsed as the JSON document. Callers pass
// c.ErrOrStderr() and call it before the dry-run branch, so the note also
// precedes a preview.
func NoteQualityRateThresholdPercent(w io.Writer, metricType string, threshold float64) {
	if !strings.EqualFold(metricType, "QUALITY_RATE") {
		return
	}
	// A NaN fails both comparisons and stays silent.
	if !(threshold > 0 && threshold <= 1) {
		return
	}
	t := strconv.FormatFloat(threshold, 'f', -1, 64)
	// Rounded at six decimal places, so 0.29 prints 29 and not 28.999999999999996.
	p := strconv.FormatFloat(math.Round(threshold*100*1e6)/1e6, 'f', -1, 64)
	fmt.Fprintf(w, "note: a QUALITY_RATE --threshold is read as a percent: --threshold %s means %s%%, not %s%%; pass %s for %s%%.\n", t, t, p, p, p)
}

// WarnUnscopedQualityRateAfterUpdate writes one warning line to w when rule,
// the document an anomaly PUT returned, has metric QUALITY_RATE and no
// TASK_TYPE filter (WR-03, D-33-13 on the update path). Such a rule covers
// every job type, and the guardrail commands do not find it.
//
// It never refuses: the update has already been applied. Like
// WarnUnscopedQualityRate it writes under --json and --quiet, because stderr is
// never parsed as the JSON document. It reads only the PUT response, so it
// costs no request. A response with no metricType string is left silent.
func WarnUnscopedQualityRateAfterUpdate(w io.Writer, rule map[string]interface{}) {
	metricType, _ := rule["metricType"].(string)
	if !strings.EqualFold(metricType, "QUALITY_RATE") {
		return
	}
	filters, _ := rule["filters"].([]interface{})
	if hasTaskTypeFilter(filters) {
		return
	}
	id, _ := rule["id"].(string)
	fmt.Fprintf(w, "warning: rule %q has metric QUALITY_RATE and no TASK_TYPE filter after this update, so it covers every job type and 'revenium jobs types guardrail' does not find it. To guard one job type, add a TASK_TYPE filter to this rule, or delete it and use 'revenium jobs types guardrail set <type>'.\n", id)
}

// NoteUnscopedQualityRateDryRun writes one note line to w when filters, the
// list an anomalies update --dry-run would send, holds no TASK_TYPE filter
// (D-33-16). A dry run issues no request, so it cannot read the rule's metric;
// the sentence is therefore conditional on the metric being QUALITY_RATE,
// and the guardrail commands do not find such a rule. Callers invoke it only
// when the update overlay carries filters.
func NoteUnscopedQualityRateDryRun(w io.Writer, filters []interface{}) {
	if hasTaskTypeFilter(filters) {
		return
	}
	fmt.Fprintln(w, "note: if this rule's metric is QUALITY_RATE, this update leaves it with no TASK_TYPE filter, so it then covers every job type and 'revenium jobs types guardrail' does not find it.")
}

// hasTaskTypeFilter reports whether any filter object scopes the rule by
// TASK_TYPE, whatever its operator. The create warning, the update warning and
// the dry-run note all share it, so they cannot disagree about what scopes a
// rule.
func hasTaskTypeFilter(filters []interface{}) bool {
	for _, f := range filters {
		if m, ok := f.(map[string]interface{}); ok && m["dimension"] == "TASK_TYPE" {
			return true
		}
	}
	return false
}

func containsString(set []string, s string) bool {
	for _, v := range set {
		if v == s {
			return true
		}
	}
	return false
}
