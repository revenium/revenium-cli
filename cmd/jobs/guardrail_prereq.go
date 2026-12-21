package jobs

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"strings"

	rerrors "github.com/revenium/revenium-cli/internal/errors"
)

// qualityRatePrerequisite is the one sentence that states what the platform
// needs before it accepts a quality guardrail. The rejection hint, the help
// text and the --dry-run note all reuse it so they cannot drift apart.
const qualityRatePrerequisite = "the platform requires the job type's economics contract to declare " +
	"a quality_rate metric with resolution PER_JOB (one declared with resolution PERIOD does not count)"

// explainQualityRatePrerequisite appends the remedy to a guardrail write that
// the platform refused because jobType's economics contract does not declare a
// PER_JOB quality_rate metric. Any other error is returned as the identical
// value.
//
// What was observed: on the dev host on 2026-11-03 the platform answered a
// guardrail create for a job type without that declaration with HTTP 400 and
// the message "QUALITY_RATE requires job type 'probe' to declare a PER_JOB
// 'quality_rate' metric; the rule would otherwise never fire". The match is a
// 400 or 422 whose message or body names the lowercase metric key
// (qualityRateKey). The uppercase metric type QUALITY_RATE alone does not
// match: every guardrail write carries it, so it says nothing about the cause.
//
// Why the remedy rides inside the *APIError: under --json, main.go renders
// only apiErr.Message, so text in a fmt wrapper around the error would be
// lost there. The result keeps the original StatusCode and Body, so the exit
// code stays 4, and its Message starts with err.Error() unchanged, so the
// platform's own words always come first.
//
// Why there is deliberately no pre-check: neither published OpenAPI spec
// documents the rule. A local guard that read the economics contract and
// refused on its contents could block guardrails the platform accepts, should
// it relax or reshape the rule. The platform stays the authority; this only
// explains its answer.
func explainQualityRatePrerequisite(err error, jobType string) error {
	if err == nil {
		return nil
	}
	var apiErr *rerrors.APIError
	if !stderrors.As(err, &apiErr) {
		return err
	}
	if apiErr.StatusCode != http.StatusBadRequest && apiErr.StatusCode != http.StatusUnprocessableEntity {
		return err
	}
	if !strings.Contains(apiErr.Message, qualityRateKey) && !strings.Contains(apiErr.Body, qualityRateKey) {
		return err
	}

	// jobType has passed cmd.ValidResourceID and is the operator's own
	// argument, so the command lines print it raw; the first line quotes it.
	remedy := fmt.Sprintf("Job type %q cannot have a quality guardrail yet: %s.\n"+
		"Declare it, then run this command again:\n"+
		"  1. revenium jobs types economics get %s --json > economics.json"+
		"   (not found means the type has no economics contract yet; start a new document)\n"+
		`  2. add {"key": "quality_rate", "resolution": "PER_JOB", ...} to its "metrics" array,`+
		" with the type, direction and aggregation you report it under\n"+
		"  3. revenium jobs types economics set %s --file economics.json --dry-run,"+
		" then the same command without --dry-run",
		jobType, qualityRatePrerequisite, jobType, jobType)

	return &rerrors.APIError{
		StatusCode: apiErr.StatusCode,
		Message:    err.Error() + "\n\n" + remedy,
		Body:       apiErr.Body,
	}
}
