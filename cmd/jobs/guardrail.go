package jobs

import (
	"context"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// guardrailCmd is the parent `guardrail` sub-resource under `jobs types`
// (D-33-01).
//
// This file declares NO package initializer. Go runs package initializers in
// lexical filename order, and guardrail.go sorts before types.go, so an
// initializer here would run first and see a nil typesCmd — registering
// nothing, or panicking. Registration therefore lives in types.go and calls
// initGuardrail() below, mirroring economics.go.
var guardrailCmd = &cobra.Command{
	Use:   "guardrail",
	Short: "Set, read and clear a job type's quality guardrail",
	Long: "Set, read and clear a job type's quality guardrail.\n\n" +
		"A quality guardrail is the AI anomaly rule with metric QUALITY_RATE,\n" +
		"alert type THRESHOLD and operator LESS_THAN, scoped by a single\n" +
		"`TASK_TYPE IS <type>` filter. These commands find, change and delete\n" +
		"only rules of that shape. Any other QUALITY_RATE rule scoped to the\n" +
		"type alone is reported on stderr and never changed. 'set' refuses to\n" +
		"add a guardrail beside one that is also a floor (alert type THRESHOLD\n" +
		"with operator LESS_THAN or LESS_THAN_OR_EQUAL_TO) unless\n" +
		"--allow-other-quality-rules is passed, and adds it beside any other.\n" +
		"The guardrail alerts when the job type's quality rate falls below the\n" +
		"floor you set. Whether the console's Edit\n" +
		"Job Type dialog shows a guardrail set here, and whether these commands\n" +
		"find one set there, is not yet confirmed.\n\n" +
		"Before it accepts a guardrail, " + qualityRatePrerequisite + ";\n" +
		"declare it with 'revenium jobs types economics set <type>'.",
	Example: `  # Alert when user_memory_update quality falls below 95% after 30 scored responses
  revenium jobs types guardrail set user_memory_update --min-quality 0.95 --min-samples 30

  # Show the guardrail, or say there is none
  revenium jobs types guardrail get user_memory_update

  # Remove it without confirmation; succeeds when there is none
  revenium jobs types guardrail delete user_memory_update --yes`,
}

// noGuardrailSentence is what `guardrail get` (and `delete`, when there is
// nothing to delete) prints for a job type with no guardrail. It mirrors the
// console's empty-state wording (D-33-03; the deliberate empty-state branch is
// D-27-09's). Whether the console and these commands agree on which rule is
// the guardrail is not confirmed; see guardrailCmd.Long.
const noGuardrailSentence = "No quality guardrail is set for this job type."

// initGuardrail registers the guardrail subcommands. Called from types.go's
// package initializer after typesCmd is assigned — see the comment on
// guardrailCmd for why it is not called from this file.
func initGuardrail() {
	guardrailCmd.AddCommand(newGuardrailGetCmd())
	guardrailCmd.AddCommand(newGuardrailSetCmd())
	guardrailCmd.AddCommand(newGuardrailDeleteCmd())
}

// isGuardrailFor reports whether rule is jobType's quality guardrail (D-33-04).
//
// The identity is the rule's shape, never its name: metricType QUALITY_RATE,
// alertType THRESHOLD, operatorType LESS_THAN, and EXACTLY ONE TASK_TYPE
// filter, whose operator is IS and whose value is a string byte-equal to
// jobType. Names are console-editable, so matching on name or label would
// attach the guardrail to whatever a human last typed.
//
// A guardrail is a floor by definition: a THRESHOLD rule that fires
// when the quality rate drops LESS_THAN the value set. A QUALITY_RATE rule of
// any other alert type (RELATIVE_CHANGE, CUMULATIVE_USAGE) or operator
// (GREATER_THAN, LESS_THAN_OR_EQUAL_TO, ...) scoped to the type belongs to the
// generic anomaly commands. Matching it would let `guardrail set` overwrite
// its threshold with a floor value while it kept its own operator.
//
// A TASK_TYPE IN rule is never a match, even one carrying a single value: an
// IN rule is a multi-type rule owned by the generic anomaly commands, and
// treating it as one type's guardrail would let `guardrail set` rewrite a rule
// that also guards other types. Two TASK_TYPE filters are likewise never a
// match. Filters on other dimensions (MODEL, PROVIDER, ...) are ignored:
// D-33-04 constrains only TASK_TYPE.
//
// `filters` is `['array','null']` on the wire, so every type assertion uses
// the comma-ok form: null, absent, non-string or a malformed element reads as
// "not a match" and never panics. The same holds for alertType and
// operatorType.
func isGuardrailFor(rule map[string]interface{}, jobType string) bool {
	if metric, _ := rule["metricType"].(string); metric != "QUALITY_RATE" {
		return false
	}
	if alert, _ := rule["alertType"].(string); alert != "THRESHOLD" {
		return false
	}
	if op, _ := rule["operatorType"].(string); op != "LESS_THAN" {
		return false
	}
	filters, _ := rule["filters"].([]interface{})
	taskTypeFilters := 0
	hit := false
	for _, f := range filters {
		m, _ := f.(map[string]interface{})
		if dim, _ := m["dimension"].(string); dim != "TASK_TYPE" {
			continue
		}
		taskTypeFilters++
		op, _ := m["operator"].(string)
		value, isString := m["value"].(string)
		hit = op == "IS" && isString && value == jobType
	}
	return taskTypeFilters == 1 && hit
}

// isNearGuardrailFor reports whether rule is a near-miss of jobType's
// guardrail: a QUALITY_RATE rule scoped to jobType alone that isGuardrailFor
// rejects, because its alert type, operator or filter form differs.
//
// Scoped to jobType alone means the rule's filters hold exactly one TASK_TYPE
// element, and it names only jobType: operator IS with a string value
// byte-equal to jobType, or operator IN with a one-element `values` list
// holding that string. Filters on other dimensions are ignored, as in
// isGuardrailFor.
//
// These rules are reported and never written: `set` refuses to create a
// guardrail beside one only when isFloorLike also accepts it (unless
// --allow-other-quality-rules is passed), and every guardrail command names
// them on stderr. The
// definition follows WR-01's recommended fix. The guardrail identity itself
// (D-33-04, D-33-06) is unchanged: a near-miss is never treated as the
// guardrail.
//
// Every type assertion uses the comma-ok form, so a null, absent, non-string
// or malformed field reads as "not a near-miss" and never panics.
func isNearGuardrailFor(rule map[string]interface{}, jobType string) bool {
	if metric, _ := rule["metricType"].(string); metric != "QUALITY_RATE" {
		return false
	}
	filters, _ := rule["filters"].([]interface{})
	taskTypeFilters := 0
	namesOnlyType := false
	for _, f := range filters {
		m, _ := f.(map[string]interface{})
		if dim, _ := m["dimension"].(string); dim != "TASK_TYPE" {
			continue
		}
		taskTypeFilters++
		namesOnlyType = false
		op, _ := m["operator"].(string)
		switch op {
		case "IS":
			value, isString := m["value"].(string)
			namesOnlyType = isString && value == jobType
		case "IN":
			if values, _ := m["values"].([]interface{}); len(values) == 1 {
				value, isString := values[0].(string)
				namesOnlyType = isString && value == jobType
			}
		}
	}
	return taskTypeFilters == 1 && namesOnlyType && !isGuardrailFor(rule, jobType)
}

// isFloorLike reports whether rule is a floor: whether it could fire on the
// same "quality fell below X" condition as the guardrail. That holds when its
// alert type is THRESHOLD and its operator is LESS_THAN or
// LESS_THAN_OR_EQUAL_TO. `set` refuses to create a guardrail beside a
// near-miss that is a floor, because the two would alert on the same low
// quality.
//
// An absent, null or non-string alertType or operatorType reads as "" and
// therefore as a floor. That is the safe direction: a rule whose shape cannot
// be read is refused rather than duplicated, and --allow-other-quality-rules
// exists for the operator who wants both.
//
// THRESHOLD with DECREASES_BY or PERCENT_DECREASE is not a floor: those
// operators detect a drop, not a level. An unknown non-empty alert type or
// operator is not a floor either, so `set` creates beside it and names it.
func isFloorLike(rule map[string]interface{}) bool {
	alert, _ := rule["alertType"].(string)
	op, _ := rule["operatorType"].(string)
	return (alert == "" || alert == "THRESHOLD") &&
		(op == "" || op == "LESS_THAN" || op == "LESS_THAN_OR_EQUAL_TO")
}

// convertibleInPlace reports whether
// 'revenium anomalies update <id> --filter TASK_TYPE:IS:<type>' makes rule the
// guardrail and changes nothing else: its alert type is THRESHOLD, its
// operator is LESS_THAN, and it has no filter on any dimension but TASK_TYPE.
//
// The update has no operator flag, so it cannot fix the operator, and its
// --filter replaces the whole filter list, so on any other rule it would drop
// a MODEL or other-dimension filter and widen the rule's scope. Only a rule
// this accepts becomes the guardrail without losing scope.
//
// An absent or null filters key reads as no filter and is accepted. A non-object
// element, or one whose dimension is absent or not a string, is rejected, as is
// an absent, null or non-string alertType or operatorType.
func convertibleInPlace(rule map[string]interface{}) bool {
	if alert, _ := rule["alertType"].(string); alert != "THRESHOLD" {
		return false
	}
	if op, _ := rule["operatorType"].(string); op != "LESS_THAN" {
		return false
	}
	filters, _ := rule["filters"].([]interface{})
	for _, f := range filters {
		m, ok := f.(map[string]interface{})
		if !ok {
			return false
		}
		if dim, _ := m["dimension"].(string); dim != "TASK_TYPE" {
			return false
		}
	}
	return true
}

// joinRuleIDs joins ids for a sentence: one id as is, two as "a and b", three
// or more as "a, b and c". The ids are already rendered for the terminal.
func joinRuleIDs(ids []string) string {
	switch len(ids) {
	case 0:
		return ""
	case 1:
		return ids[0]
	}
	return strings.Join(ids[:len(ids)-1], ", ") + " and " + ids[len(ids)-1]
}

// findGuardrails lists every anomaly rule in the configured team, across every
// page, and partitions them: matches are the rules isGuardrailFor accepts, and
// nearMisses the rules isNearGuardrailFor accepts. Both are sorted by id so that
// every listing built from them (the 2+ refusal, the near-miss refusal and
// notes) is deterministic. Finding the near-misses costs no extra request.
//
// The path is a literal at the call site so tools/coverage-audit attributes
// the read to this command. teamId reaches the query string through
// internal/api's resolveURL; the endpoint marks it required.
func findGuardrails(ctx context.Context, jobType string) (matches, nearMisses []map[string]interface{}, err error) {
	var rules []map[string]interface{}
	if err := cmd.APIClient.DoList(ctx, "/v2/api/sources/ai/anomaly",
		api.ListOptions{Page: -1, PageSize: 100, FetchAll: true}, &rules); err != nil {
		return nil, nil, err
	}
	for _, r := range rules {
		switch {
		case isGuardrailFor(r, jobType):
			matches = append(matches, r)
		case isNearGuardrailFor(r, jobType):
			nearMisses = append(nearMisses, r)
		}
	}
	sortByID(matches)
	sortByID(nearMisses)
	return matches, nearMisses, nil
}

// sortByID sorts rules by id, stably, in place.
func sortByID(rules []map[string]interface{}) {
	sort.SliceStable(rules, func(i, j int) bool {
		return str(rules[i], "id") < str(rules[j], "id")
	})
}

// guardrailName is the rule's display name: `name`, falling back to `label`,
// which the server sets from the name.
func guardrailName(rule map[string]interface{}) string {
	if n := str(rule, "name"); n != "" {
		return n
	}
	return str(rule, "label")
}

// terminalSafeID returns id unchanged when every rune is printable, and its Go
// quoted form otherwise.
//
// Rule ids come from the server and names are console-editable, and the
// two-or-more refusal lists both so the operator can copy ids into
// `revenium anomalies update|delete <id>`. A newline, carriage return or ANSI
// escape in either could forge a listing line or rewrite the terminal. Names
// are always quoted; an ordinary id stays bare so it can be copied as is,
// while a hostile one is quoted and cannot inject anything.
func terminalSafeID(id string) string {
	for _, r := range id {
		if !unicode.IsPrint(r) {
			return strconv.Quote(id)
		}
	}
	return id
}

// lookupGuardrail returns jobType's guardrail: nil when there is none, the
// rule when there is exactly one, and an error when there are two or more. It
// also returns the type's near-misses (isNearGuardrailFor), sorted by id, so
// each caller can name them; they come from the same list GET.
//
// The plural case refuses rather than picks (D-33-04: never guess). Any choice
// — first by id, newest, enabled — would silently write to one rule and leave
// the other firing, so the operator is shown every candidate and told how to
// get back to one.
func lookupGuardrail(ctx context.Context, jobType string) (rule map[string]interface{}, nearMisses []map[string]interface{}, err error) {
	matches, nearMisses, err := findGuardrails(ctx, jobType)
	if err != nil {
		return nil, nil, err
	}
	switch len(matches) {
	case 0:
		return nil, nearMisses, nil
	case 1:
		return matches[0], nearMisses, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "found %d quality guardrails for job type %q; refusing to choose one:\n",
		len(matches), jobType)
	for _, m := range matches {
		fmt.Fprintf(&b, "  %s  %q\n", terminalSafeID(str(m, "id")), guardrailName(m))
	}
	b.WriteString("Keep one: change it with 'revenium anomalies update <id>' and remove the rest with 'revenium anomalies delete <id>'.")
	// A lookup that matched several records is a ValidationError (exit 4),
	// not a plain error (exit 1), so scripts can tell this refusal apart.
	return nil, nil, &apierrors.ValidationError{Message: b.String()}
}

// describeNearGuardrail renders the part of a near-miss that differs from the
// guardrail shape: `alert type <A>, operator <O>, filters <F>`. A string
// alertType or operatorType is %q-quoted; an absent, null or non-string one
// reads `none`. The filters are cmd.FormatAnomalyFilters' rendering, %q-quoted,
// so the refusal, the notes and the anomaly table describe a filter the same
// way. Every part is server text, so quoting keeps a newline or escape byte
// from forging a line or reaching the terminal raw.
func describeNearGuardrail(rule map[string]interface{}) string {
	quoted := func(key string) string {
		if v, ok := rule[key].(string); ok {
			return strconv.Quote(v)
		}
		return "none"
	}
	return fmt.Sprintf("alert type %s, operator %s, filters %q",
		quoted("alertType"), quoted("operatorType"), cmd.FormatAnomalyFilters(rule["filters"]))
}

// refuseBesideNearGuardrails is `set`'s refusal when jobType has no guardrail
// but one or more near-misses that are floors: creating the guardrail beside
// one would leave two floors on the type, the duplicate WR-01 describes. The
// caller passes only the near-misses isFloorLike accepts; the rest never block
// a create. It follows the 2+ refusal's never-guess pattern (D-33-04): every
// floor is listed, in the order given, with the ways forward.
//
// The in-place conversion is offered per rule, and only for the rules
// convertibleInPlace accepts, named by id in listing order. `anomalies update`
// has no operator flag, so it cannot turn a LESS_THAN_OR_EQUAL_TO rule into the
// guardrail, and its --filter replaces the rule's whole filter list, so on a
// rule with a MODEL or other-dimension filter it would silently widen the
// rule's scope. When no listed rule is convertible the refusal says why and
// offers no update. Delete, the override and the hand-built create are offered
// for every rule. The hand-built create line carries the guardrail's default
// period, so it matches what `set` would have sent.
func refuseBesideNearGuardrails(jobType string, nearMisses []map[string]interface{}) error {
	var b strings.Builder
	if len(nearMisses) == 1 {
		fmt.Fprintf(&b, "job type %q has no quality guardrail, but 1 other QUALITY_RATE floor rule is scoped to it alone; refusing to add a guardrail beside it:\n",
			jobType)
	} else {
		fmt.Fprintf(&b, "job type %q has no quality guardrail, but %d other QUALITY_RATE floor rules are scoped to it alone; refusing to add a guardrail beside them:\n",
			jobType, len(nearMisses))
	}
	var convertible []string
	for _, m := range nearMisses {
		id := terminalSafeID(str(m, "id"))
		fmt.Fprintf(&b, "  %s  %q  %s\n", id, guardrailName(m), describeNearGuardrail(m))
		if convertibleInPlace(m) {
			convertible = append(convertible, id)
		}
	}
	b.WriteString("These commands treat as the guardrail only alert type THRESHOLD, operator LESS_THAN and one TASK_TYPE IS <type> filter. ")
	if len(convertible) > 0 {
		b.WriteString("Only " + joinRuleIDs(convertible) + " can be made the guardrail in place, with " +
			"'revenium anomalies update <id> --filter TASK_TYPE:IS:<type>' (this replaces the rule's whole filter list). ")
	} else {
		b.WriteString("No rule above can be made the guardrail in place: 'revenium anomalies update' cannot change a rule's alert type or operator, " +
			"and its --filter replaces the whole filter list, so it would drop a filter on another dimension. ")
	}
	b.WriteString("Remove a rule above with 'revenium anomalies delete <id>', or keep it and add the guardrail anyway with --allow-other-quality-rules, " +
		"or by hand with 'revenium anomalies create --name <name> --metric-type QUALITY_RATE --operator-type LESS_THAN --filter TASK_TYPE:IS:<type> --period ONE_HOUR --threshold <percent>' (95 = 95%); " +
		"either way both rules can alert on the same low quality.")
	return fmt.Errorf("%s", b.String())
}

// noteGuardrailNearMisses writes one line to w per near-miss, in the order
// given, saying it is not treated as jobType's guardrail and is never changed.
// An empty slice writes nothing, and no request is made.
//
// Callers pass c.ErrOrStderr() and call it under --json and --quiet too:
// stderr is never the JSON document (noteGuardrailExtraScope's convention).
// jobType is the operator's own argument, already checked by
// cmd.ValidResourceID, so it is printed as typed; every server string is
// escaped.
func noteGuardrailNearMisses(w io.Writer, nearMisses []map[string]interface{}, jobType string) {
	for _, m := range nearMisses {
		fmt.Fprintf(w, "note: rule %s (%q) is a QUALITY_RATE rule scoped to job type %s alone, with %s; it is not treated as the guardrail, and these commands do not change or delete it.\n",
			terminalSafeID(str(m, "id")), guardrailName(m), jobType, describeNearGuardrail(m))
	}
}

// guardrailThresholdIsPercent is the server unit of a guardrail's `threshold`.
// `--min-quality` is always a 0-1 rate; this constant decides what reaches the
// wire. True means the rate is sent multiplied by 100 (0.95 becomes 95), with
// no `isPercentage` key.
//
// What was observed: on 2026-11-04, on a test tenant, a QUALITY_RATE floor
// rule with threshold 50 and no isPercentage stayed quiet at a quality rate of
// 0.9 and fired at 0.2. Its alert event reported a triggered value of 20 for
// the stored 0.2, so the platform scales the stored rate to a percent before
// comparing it with the threshold. A companion rule with threshold 0.5 never
// fired. The platform therefore reads the threshold as a percent.
//
// What was not observed: no guardrail created in the console's Edit Job Type
// dialog has been read back, so the console's own stored threshold and
// isPercentage are unknown.
//
// The operator decided the unit on 2026-11-04: percent, with isPercentage
// omitted, because the firing behavior was unambiguous and no console rule
// contradicted it. This is also what the API reference's quality guardrail
// example sends (`threshold: 95` for 95 percent).
//
// TestGuardrailThresholdUnitIsRecordedDecision pins this value. Change the
// recorded unit decision before changing the constant.
const guardrailThresholdIsPercent = true

// toServerThreshold converts a 0-1 rate into the server threshold for the
// given unit. In percent mode the result is rounded half away from zero at six
// decimal places of percent: 0.29*100 is 28.999999999999996 in float64, and
// the server would store exactly that unrounded (Pitfall 4).
func toServerThreshold(rate float64, percent bool) float64 {
	if percent {
		return math.Round(rate*100*1e6) / 1e6
	}
	return rate
}

// fromServerThreshold converts a server threshold back into a 0-1 rate,
// rounding at eight decimal places so a stored 28.999999999999996 reads back
// as 0.29.
func fromServerThreshold(t float64, percent bool) float64 {
	if percent {
		return math.Round(t/100*1e8) / 1e8
	}
	return t
}

// rateToThreshold applies the recorded unit decision to a 0-1 rate.
func rateToThreshold(rate float64) float64 {
	return toServerThreshold(rate, guardrailThresholdIsPercent)
}

// formatMinQuality renders a rule's threshold as the rate an operator passed
// plus its percentage, e.g. `0.95 (95%)`, so the table reads the same whatever
// unit the server stores. An absent or non-numeric threshold renders as —.
func formatMinQuality(rule map[string]interface{}) string {
	t, ok := floatAt(rule, "threshold")
	if !ok {
		return undeclared
	}
	rate := fromServerThreshold(t, guardrailThresholdIsPercent)
	pct := math.Round(rate*100*1e6) / 1e6
	return strconv.FormatFloat(rate, 'f', -1, 64) + " (" + strconv.FormatFloat(pct, 'f', -1, 64) + "%)"
}

// anomalyPeriodDurations is the periodDuration enum of AIAnomalyResource_Write
// (D-33-08, D-27-11), less the two periods the platform refuses for a quality
// guardrail (see rejectedGuardrailPeriods).
//
// It is NOT cmd.ValidatePeriod's enum: that list (HOUR, EIGHT_HOURS, ...)
// belongs to the analytics endpoints, and its HOUR is not a legal anomaly
// period. Reusing it would accept values the server rejects and refuse ones it
// accepts.
var anomalyPeriodDurations = []string{
	"FIFTEEN_MINUTES", "THIRTY_MINUTES",
	"ONE_HOUR", "TWELVE_HOURS", "TWENTY_FOUR_HOURS", "SEVEN_DAYS",
	"THIRTY_DAYS", "DAILY", "WEEKLY", "MONTHLY", "QUARTERLY",
}

// rejectedGuardrailPeriods are in the write schema's periodDuration enum, but
// the platform answers a QUALITY_RATE rule that uses one with HTTP 400:
// "periodDuration ONE_MINUTE is no longer supported; use FIFTEEN_MINUTES or
// longer" (observed 2026-11-04 for both). They are refused locally so the
// operator hears why before any request.
var rejectedGuardrailPeriods = []string{"ONE_MINUTE", "FIVE_MINUTES"}

// validateAnomalyPeriod refuses a --period outside anomalyPeriodDurations,
// naming every legal value.
func validateAnomalyPeriod(p string) error {
	for _, v := range anomalyPeriodDurations {
		if p == v {
			return nil
		}
	}
	for _, v := range rejectedGuardrailPeriods {
		if p == v {
			return fmt.Errorf("invalid --period %q: the platform rejects quality guardrail periods shorter than FIFTEEN_MINUTES; must be one of %s",
				p, strings.Join(anomalyPeriodDurations, ", "))
		}
	}
	return fmt.Errorf("invalid --period %q: must be one of %s",
		p, strings.Join(anomalyPeriodDurations, ", "))
}

// guardrailDefaultPeriod is the --period a guardrail gets when none is passed.
//
// No guardrail created in the console's Edit Job Type dialog has been read
// back, so the console's default period has not been observed. ONE_HOUR
// follows the API reference's quality guardrail example and is unconfirmed
// against the console. The generic anomaly commands default to DAILY; the
// guardrail deliberately does not.
const guardrailDefaultPeriod = "ONE_HOUR"

// guardrailTableDef is the guardrail's single-row table (D-33-03). Status is
// filled from the boolean `enabled` as enabled/disabled, which statusStyle
// already colors.
var guardrailTableDef = output.TableDef{
	Headers:      []string{"ID", "Min Quality", "Min Samples", "Period", "Status", "Notify", "Created"},
	StatusColumn: 4,
}

// guardrailRows builds the one explicit, ordered row for rule. Numeric cells go
// through num()/formatMinQuality, never str(), which would print a large count
// in scientific notation.
func guardrailRows(rule map[string]interface{}) [][]string {
	period := undeclared
	if p, ok := rule["periodDuration"].(string); ok && p != "" {
		period = p
	}

	status := undeclared
	if enabled, ok := rule["enabled"].(bool); ok {
		if enabled {
			status = "enabled"
		} else {
			status = "disabled"
		}
	}

	notify := undeclared
	if addrs, ok := rule["notificationAddresses"].([]interface{}); ok {
		var parts []string
		for _, a := range addrs {
			if s, isString := a.(string); isString {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			notify = strings.Join(parts, ", ")
		}
	}

	return [][]string{{
		str(rule, "id"),
		formatMinQuality(rule),
		num(rule, "minSampleCount", "%.0f"),
		period,
		status,
		notify,
		output.TimestampVal(rule, "created"),
	}}
}

// renderGuardrail renders rule as its table row. The rule is passed untouched
// as Render's third argument, so --json is the server resource verbatim.
func renderGuardrail(rule map[string]interface{}) error {
	return cmd.Output.Render(guardrailTableDef, guardrailRows(rule), rule)
}
