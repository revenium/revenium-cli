package jobs

import (
	"fmt"
	"math"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/dryrun"
)

// guardrailSetFlags holds `guardrail set`'s flag values.
type guardrailSetFlags struct {
	minQuality float64
	minSamples int
	period     string
	notify     []string
	name       string
	enabled    bool

	allowOtherQualityRules bool
}

// newGuardrailSetCmd builds `revenium jobs types guardrail set <type>` —
// JOBS-21.
//
// The job type is never a path segment: it travels as the TASK_TYPE filter's
// value in the JSON body, and every request goes to the literal
// /v2/api/sources/ai/anomaly path.
//
// Order inside RunE is load-bearing:
//
//  1. requireTeam() — the list endpoint requires teamId, and the lookup is
//     only meaningful inside one team (D-33-15).
//  2. Local validation of every supplied flag, before any request.
//  3. --dry-run, before the lookup: CONTEXT.md's dry-run contract is zero
//     requests, the lookup GET included (D-33-16).
//  4. The cross-page lookup, then create (no match), update in place (one
//     match) or refuse: on two or more matches, or on no match beside a
//     near-miss that isFloorLike accepts unless --allow-other-quality-rules
//     is passed. Each run issues at most one write, and never one to a
//     near-miss.
func newGuardrailSetCmd() *cobra.Command {
	f := guardrailSetFlags{}

	c := &cobra.Command{
		Use:   "set <type>",
		Short: "Create or update a job type's quality guardrail",
		Long: "Create or update a job type's quality guardrail.\n\n" +
			"--min-quality is a rate from 0 to 1 (0.95 = 95%). The guardrail fires\n" +
			"when the job type's quality rate falls below it, once at least\n" +
			"--min-samples scored responses have arrived.\n\n" +
			"Prerequisite: " + qualityRatePrerequisite + ".\n" +
			"Check it with 'revenium jobs types economics get <type>' and declare it with\n" +
			"'revenium jobs types economics set <type> --file <path>'; without it the\n" +
			"platform rejects the guardrail, because a guardrail with no per-job\n" +
			"quality_rate facts would never fire.\n\n" +
			"With no guardrail for the type, 'set' refuses to create one beside\n" +
			"another QUALITY_RATE floor rule scoped to the type alone (alert type\n" +
			"THRESHOLD with operator LESS_THAN or LESS_THAN_OR_EQUAL_TO, or either\n" +
			"missing) and lists it; pass --allow-other-quality-rules to create the\n" +
			"guardrail anyway. Beside any other QUALITY_RATE rule scoped to the type\n" +
			"alone, it creates the guardrail and names that rule on stderr. The\n" +
			"override never chooses between two or more guardrails.",
		Args:        cobra.MatchAll(cobra.ExactArgs(1), cmd.ValidResourceID), // CF-17
		Annotations: map[string]string{"mutating": "true"},                   // D-16
		Example: `  # Alert when claim-review quality falls below 95% after 30 scored responses
  revenium jobs types guardrail set claim-review --min-quality 0.95 --min-samples 30

  # Evaluate hourly and email the on-call address
  revenium jobs types guardrail set claim-review --min-quality 0.9 --period ONE_HOUR --notify ops@example.com

  # Create the guardrail disabled
  revenium jobs types guardrail set claim-review --min-quality 0.95 --enabled=false

  # Create it even though another quality floor rule covers the type
  revenium jobs types guardrail set claim-review --min-quality 0.95 --allow-other-quality-rules

  # Preview the request without sending anything
  revenium jobs types guardrail set claim-review --min-quality 0.95 --dry-run`,
		RunE: func(c *cobra.Command, args []string) error {
			// D-33-15: refuse before anything reaches the wire. This must
			// stay the first statement.
			if err := requireTeam(); err != nil {
				return err
			}

			// Local validation, each only when its flag was supplied, so
			// an omitted flag is never refused for its zero value.
			if c.Flags().Changed("min-quality") {
				q := f.minQuality
				if math.IsNaN(q) || math.IsInf(q, 0) || q < 0 || q > 1 {
					return fmt.Errorf("invalid --min-quality %v: must be a rate between 0 and 1 (0.95 = 95%%)", q)
				}
			}
			// name is required by the write schema: an empty one would be a
			// server 400, so it is refused here, before any request.
			if c.Flags().Changed("name") && strings.TrimSpace(f.name) == "" {
				return fmt.Errorf("invalid --name: must not be empty or blank")
			}
			if c.Flags().Changed("min-samples") {
				if f.minSamples < 1 || f.minSamples > math.MaxInt32 {
					return fmt.Errorf("invalid --min-samples %d: must be between 1 and 2147483647", f.minSamples)
				}
			}
			if c.Flags().Changed("period") {
				if err := validateAnomalyPeriod(f.period); err != nil {
					return err
				}
			}

			// D-33-05 documents the range as [0, 1] inclusive, and refusing 0
			// would narrow a documented range, so a floor that can never fire
			// is warned about, not refused. It prints after every refusal, so
			// a refused run never shows it, and before the dry-run branch, so
			// a preview does.
			if c.Flags().Changed("min-quality") && f.minQuality == 0 {
				fmt.Fprintln(c.ErrOrStderr(),
					"note: --min-quality 0 never fires: a quality rate cannot fall below 0. "+
						"Use --enabled=false to pause a guardrail instead.")
			}

			// --dry-run cannot look the rule up (that would be a request).
			// With --min-quality it previews the create body; without it,
			// no create is possible, so it previews the update overlay.
			if cmd.DryRun() {
				if !c.Flags().Changed("min-quality") {
					return updateGuardrail(c, args[0], "", &f, true)
				}
				return createGuardrail(c, args[0], &f, true)
			}

			rule, nearMisses, err := lookupGuardrail(c.Context(), args[0])
			if err != nil {
				return err
			}
			if rule == nil {
				// A QUALITY_RATE floor rule already scoped to the type
				// alone: creating the guardrail beside it would leave two
				// floors. Refuse before the --min-quality check, so the
				// refusal wins either way. --allow-other-quality-rules is
				// read here and nowhere else: two or more matching
				// guardrails were already refused by lookupGuardrail above,
				// so the override can never reach that refusal. nearMisses
				// is sorted by id, and so is floors.
				var floors []map[string]interface{}
				for _, m := range nearMisses {
					if isFloorLike(m) {
						floors = append(floors, m)
					}
				}
				if len(floors) > 0 && !f.allowOtherQualityRules {
					return refuseBesideNearGuardrails(args[0], floors)
				}
				if !c.Flags().Changed("min-quality") {
					return fmt.Errorf("no quality guardrail exists for job type %q; --min-quality is required to create one", args[0])
				}
				if err := createGuardrail(c, args[0], &f, false); err != nil {
					return err
				}
				// The override is never silent: both floors can now alert.
				switch {
				case len(floors) == 1:
					fmt.Fprintf(c.ErrOrStderr(),
						"note: --allow-other-quality-rules: created the guardrail beside 1 other QUALITY_RATE floor rule scoped to job type %s alone; both can alert on the same low quality.\n",
						args[0])
				case len(floors) > 1:
					fmt.Fprintf(c.ErrOrStderr(),
						"note: --allow-other-quality-rules: created the guardrail beside %d other QUALITY_RATE floor rules scoped to job type %s alone; each can alert on the same low quality.\n",
						len(floors), args[0])
				}
				noteGuardrailNearMisses(c.ErrOrStderr(), nearMisses, args[0])
				return nil
			}

			// Exactly one match: update it in place (D-33-09). Two or more
			// never reach here — lookupGuardrail refused them above, so
			// set never writes to a rule it had to choose. Near-misses are
			// never written; they are named after the update.
			id, _ := rule["id"].(string)
			if id == "" {
				return fmt.Errorf("quality guardrail for job type %q has no id", args[0])
			}
			if err := updateGuardrail(c, args[0], id, &f, false); err != nil {
				return err
			}
			noteGuardrailNearMisses(c.ErrOrStderr(), nearMisses, args[0])
			return nil
		},
	}

	// D-05: long-flag-only convention for resource fields.
	c.Flags().Float64Var(&f.minQuality, "min-quality", 0,
		"Lowest acceptable quality rate, 0-1 (0.95 = 95%); required when the job type has no guardrail yet")
	c.Flags().IntVar(&f.minSamples, "min-samples", 0,
		"Scored responses required before the guardrail can fire (1-2147483647). Omitted on create, the server applies a one-sample floor; omitted on update, the stored floor is kept")
	c.Flags().StringVar(&f.period, "period", guardrailDefaultPeriod,
		"Evaluation window: "+strings.Join(anomalyPeriodDurations, ", "))
	c.Flags().StringSliceVar(&f.notify, "notify", []string{}, "Notification email address (repeatable)")
	c.Flags().StringVar(&f.name, "name", "", `Rule name (default "Quality guardrail: <type>")`)
	c.Flags().BoolVar(&f.enabled, "enabled", true,
		"Whether the guardrail is active; --enabled=false disables it without deleting it")
	c.Flags().BoolVar(&f.allowOtherQualityRules, "allow-other-quality-rules", false,
		"Create the guardrail even beside another QUALITY_RATE floor rule scoped to the job type alone (both can then alert); never overrides the refusal when two or more guardrails match")

	return c
}

// createGuardrail POSTs jobType's guardrail, or renders the request when
// preview is set.
//
// The body is ONE literal map built in this function, every key a string
// literal, so tools/coverage-audit attributes each field to this command. A
// builder that returned the map would hide them.
//
// isPercentage is deliberately absent. On 2026-11-04 a QUALITY_RATE floor rule
// with threshold 50 and no isPercentage stayed quiet at a quality rate of 0.9
// and fired at 0.2, so the platform reads an unflagged threshold as a
// percent. The operator decided on that basis to keep sending the threshold
// as a percent and to omit the key, as the API reference's quality guardrail
// example does. What the console's Edit Job Type dialog stores for
// isPercentage has not been observed. The unit of `threshold` is
// guardrailThresholdIsPercent's — see its comment.
func createGuardrail(c *cobra.Command, jobType string, f *guardrailSetFlags, preview bool) error {
	name := "Quality guardrail: " + jobType // D-33-05a
	if c.Flags().Changed("name") {
		name = f.name
	}

	body := map[string]interface{}{
		"name":           name,
		"alertType":      "THRESHOLD",
		"metricType":     "QUALITY_RATE",
		"operatorType":   "LESS_THAN", // D-33-06
		"threshold":      rateToThreshold(f.minQuality),
		"periodDuration": f.period,
		"enabled":        f.enabled,
		// Prod ignores firing on write; dev 2.20.0 still requires it.
		"firing": false,
		// Explicit, although DoCreate would inject it, so --dry-run shows
		// the team the rule lands in (D-33-15).
		"teamId":                cmd.APIClient.TeamID,
		"notificationAddresses": f.notify,
		"slackConfigurations":   []interface{}{},
		"webhookConfigurations": []interface{}{},
		"filters": []interface{}{
			map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": jobType},
		},
	}

	// D-33-07: minSampleCount is sent only when supplied. Omitted, the server
	// applies a one-sample floor, which the operator is told about.
	if c.Flags().Changed("min-samples") {
		body["minSampleCount"] = f.minSamples
	} else {
		fmt.Fprintln(c.ErrOrStderr(),
			"note: no --min-samples given, so the server applies a one-sample floor: "+
				"this guardrail fires on the first low quality score. "+
				"Pass --min-samples N to wait for N scored responses.")
	}

	if preview {
		fmt.Fprintf(c.ErrOrStderr(),
			"note: --dry-run skipped the guardrail lookup, so no request was made. "+
				"A real run updates the existing quality guardrail for %s if there is one, "+
				"and otherwise creates the rule shown, unless another QUALITY_RATE floor rule is scoped to %s alone, "+
				"in which case it refuses without --allow-other-quality-rules; "+
				"any other QUALITY_RATE rule scoped to %s alone is named on stderr after the create.\n",
			jobType, jobType, jobType)
		fmt.Fprintf(c.ErrOrStderr(),
			"note: "+qualityRatePrerequisite+"; check with 'revenium jobs types economics get %s'.\n", jobType)
		return dryrun.Render(cmd.Output, "create", "quality guardrail", "/v2/api/sources/ai/anomaly", body)
	}

	var result map[string]interface{}
	if err := cmd.APIClient.DoCreate(c.Context(), "/v2/api/sources/ai/anomaly", body, &result); err != nil {
		return explainQualityRatePrerequisite(err, jobType)
	}
	return renderGuardrail(result)
}

// updateGuardrail overlays the passed flags on jobType's one guardrail, ruleID,
// through DoUpdate's GET-merge-PUT, or renders the overlay when preview is set
// (ruleID is then unknown and ignored).
//
// Only the flags the operator passed change the rule (D-33-08): every other
// field, filters and minSampleCount included, goes back exactly as the GET
// returned it. `filters`, `metricType`, `operatorType` and `alertType` are
// never overlaid — they are what makes the rule this type's guardrail, and
// the predicate owns them (D-33-06).
//
// The overlay is ONE literal map built in this function, every key a string
// literal, so tools/coverage-audit attributes each field to this command.
func updateGuardrail(c *cobra.Command, jobType, ruleID string, f *guardrailSetFlags, preview bool) error {
	// teamId is writeOnly and never returned by the GET; DoUpdate recovers it
	// only from a non-null `team`, and a PUT without it is a 400 (RESEARCH
	// Pitfall 2). Injecting the configured team is safe HERE ONLY because
	// findGuardrails found this rule by a list scoped with ?teamId=<configured>,
	// so it can only restate the rule's own team. `anomalies update` takes an
	// arbitrary id and must NOT inject: there it could re-home the rule into
	// another team.
	updates := map[string]interface{}{"teamId": cmd.APIClient.TeamID}
	if c.Flags().Changed("min-quality") {
		updates["threshold"] = rateToThreshold(f.minQuality)
	}
	if c.Flags().Changed("min-samples") {
		updates["minSampleCount"] = f.minSamples
	}
	if c.Flags().Changed("period") {
		updates["periodDuration"] = f.period
	}
	if c.Flags().Changed("notify") {
		updates["notificationAddresses"] = f.notify
	}
	if c.Flags().Changed("name") {
		updates["name"] = f.name
	}
	if c.Flags().Changed("enabled") {
		updates["enabled"] = f.enabled
	}

	// teamId alone is not a change.
	if len(updates) == 1 {
		return fmt.Errorf("no fields specified to update: pass at least one of --min-quality, --min-samples, --period, --notify, --name, --enabled")
	}

	if preview {
		fmt.Fprintf(c.ErrOrStderr(),
			"note: --dry-run skipped the guardrail lookup, so no request was made. "+
				"A real run updates the quality guardrail for %s with these fields and keeps every field not shown; "+
				"with no guardrail for the type it needs --min-quality to create one.\n", jobType)
		return dryrun.Render(cmd.Output, "update", "quality guardrail", "/v2/api/sources/ai/anomaly/{id?}", updates)
	}

	// Bound once: tools/coverage-audit keeps only the first binding of a name
	// per function.
	rulePath := "/v2/api/sources/ai/anomaly/" + url.PathEscape(ruleID)
	var result map[string]interface{}
	if err := cmd.APIClient.DoUpdate(c.Context(), rulePath, updates, &result); err != nil {
		return explainQualityRatePrerequisite(err, jobType)
	}
	// Read from the PUT response, so the note describes the rule as the
	// server holds it now. The create path needs no note: its body carries
	// only the TASK_TYPE filter.
	noteGuardrailExtraScope(c.ErrOrStderr(), result, jobType)
	return renderGuardrail(result)
}
