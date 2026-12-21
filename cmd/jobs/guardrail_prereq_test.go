package jobs

import (
	"bytes"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	rerrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// qualityRateRejection is the platform's message, verbatim, when it refused a
// quality guardrail for the job type "probe", whose economics contract did not
// declare a PER_JOB quality_rate metric. Observed on the dev host on
// 2026-11-03 as the `message` of an HTTP 400.
const qualityRateRejection = "QUALITY_RATE requires job type 'probe' to declare a PER_JOB 'quality_rate' metric; the rule would otherwise never fire"

// qualityRateRemedy is every substring the hinted error must carry after the
// platform's message: the prerequisite and the three commands that satisfy it.
var qualityRateRemedy = []string{
	"declare a quality_rate metric with resolution PER_JOB",
	"revenium jobs types economics get probe --json > economics.json",
	`"key": "quality_rate"`,
	`"resolution": "PER_JOB"`,
	"revenium jobs types economics set probe --file economics.json",
}

// prereqRequest is one request prereqRejectingStub observed.
type prereqRequest struct {
	method      string
	escapedPath string
}

// prereqRejectingStub serves the anomaly list from page, the rule by id from
// rule, and answers writeMethod with status and {"message": message}. Anything
// else fails the test. Every request is recorded under mu, because httptest
// serves each request on its own goroutine.
type prereqRejectingStub struct {
	page        string
	rule        map[string]interface{}
	writeMethod string
	status      int
	message     string

	mu       sync.Mutex
	requests []prereqRequest
}

func (s *prereqRejectingStub) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, prereqRequest{method: r.Method, escapedPath: r.URL.EscapedPath()})
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		path := r.URL.EscapedPath()
		switch {
		case r.Method == http.MethodGet && path == anomalyCollectionPath:
			fmt.Fprint(w, s.page)
		case r.Method == http.MethodGet && s.rule != nil && path == anomalyCollectionPath+"/"+str(s.rule, "id"):
			b, _ := json.Marshal(s.rule)
			_, _ = w.Write(b)
		case r.Method == s.writeMethod:
			w.WriteHeader(s.status)
			b, _ := json.Marshal(map[string]string{"message": s.message})
			_, _ = w.Write(b)
		default:
			assert.Fail(t, "unexpected request", "%s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func (s *prereqRejectingStub) all() []prereqRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]prereqRequest{}, s.requests...)
}

// assertQualityRateHint checks that err is the hinted platform rejection: an
// *APIError with status 400 and exit code 4, whose Message is the platform's
// message verbatim followed by every remedy substring.
func assertQualityRateHint(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)

	var apiErr *rerrors.APIError
	require.True(t, stderrors.As(err, &apiErr), "the hinted error must stay an *APIError, got %T", err)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.Equal(t, rerrors.ExitValidation, rerrors.ExitCodeFor(err), "a hinted rejection keeps exit code 4")

	assert.True(t, strings.HasPrefix(apiErr.Message, "Request failed (HTTP 400): "+qualityRateRejection),
		"the platform's message must lead, unreworded: %q", apiErr.Message)
	for _, want := range qualityRateRemedy {
		assert.Contains(t, apiErr.Message, want)
	}
	assert.Equal(t, apiErr.Message, err.Error(),
		"--json renders apiErr.Message, so it must carry everything the operator sees")
}

// assertNoEconomicsRequest checks that no request touched the job-type API:
// the hint replaces a pre-check, so set never reads the economics contract.
func assertNoEconomicsRequest(t *testing.T, reqs []prereqRequest) {
	t.Helper()
	for _, r := range reqs {
		assert.False(t, strings.HasPrefix(r.escapedPath, "/v2/api/jobs/"),
			"guardrail set must not pre-check the economics contract: %s %s", r.method, r.escapedPath)
	}
}

// TestGuardrailSetExplainsQualityRatePrerequisite drives a create that the
// platform rejects for the missing PER_JOB quality_rate metric. The error keeps
// the platform's text and exit code 4 and adds the commands that fix it, and
// the create stays one lookup GET then one POST.
func TestGuardrailSetExplainsQualityRatePrerequisite(t *testing.T) {
	stub := &prereqRejectingStub{
		page:        pagedAnomalies(0, 0),
		writeMethod: http.MethodPost,
		status:      http.StatusBadRequest,
		message:     qualityRateRejection,
	}
	srv := newStubServer(t, stub.handler(t))

	out, err := runGuardrailSet(t, srv.URL, "probe", "--min-quality", "0.95", "--min-samples", "30")
	assertQualityRateHint(t, err)

	reqs := stub.all()
	require.Len(t, reqs, 2, "one lookup GET then one POST; output: %s", out)
	assert.Equal(t, prereqRequest{http.MethodGet, anomalyCollectionPath}, reqs[0])
	assert.Equal(t, prereqRequest{http.MethodPost, anomalyCollectionPath}, reqs[1])
	assertNoEconomicsRequest(t, reqs)
}

// TestGuardrailSetUpdateExplainsQualityRatePrerequisite drives an update whose
// PUT the platform rejects for the missing PER_JOB quality_rate metric. The
// hint is the same as on create, and the update stays list GET, GET and PUT on
// the rule, with no POST and no economics request.
func TestGuardrailSetUpdateExplainsQualityRatePrerequisite(t *testing.T) {
	rule := anomalyRule("rule-1", "probe", nil)
	stub := &prereqRejectingStub{
		page:        pagedAnomalies(0, 1, rule),
		rule:        rule,
		writeMethod: http.MethodPut,
		status:      http.StatusBadRequest,
		message:     qualityRateRejection,
	}
	srv := newStubServer(t, stub.handler(t))

	out, err := runGuardrailSet(t, srv.URL, "probe", "--min-quality", "0.9")
	assertQualityRateHint(t, err)

	reqs := stub.all()
	require.Len(t, reqs, 3, "list GET, then GET and PUT on the rule; output: %s", out)
	assert.Equal(t, prereqRequest{http.MethodGet, anomalyCollectionPath}, reqs[0])
	assert.Equal(t, prereqRequest{http.MethodGet, anomalyCollectionPath + "/rule-1"}, reqs[1])
	assert.Equal(t, prereqRequest{http.MethodPut, anomalyCollectionPath + "/rule-1"}, reqs[2])
	for _, r := range reqs {
		assert.NotEqual(t, http.MethodPost, r.method, "an update must never POST")
	}
	assertNoEconomicsRequest(t, reqs)
}

// TestExplainQualityRatePrerequisiteLeavesOtherErrors pins the matcher's
// edges. An error it does not recognise comes back as the identical value,
// never reworded. A recognised one keeps its status, its body and everything
// err.Error() said, with the remedy after it.
func TestExplainQualityRatePrerequisiteLeavesOtherErrors(t *testing.T) {
	unchanged := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"unrelated 400", &rerrors.APIError{
			StatusCode: http.StatusBadRequest,
			Message:    "Request failed (HTTP 400): threshold must be between 0 and 100",
			Body:       `{"message":"threshold must be between 0 and 100"}`,
		}},
		{"400 naming only the uppercase metric type", &rerrors.APIError{
			StatusCode: http.StatusBadRequest,
			Message:    "Request failed (HTTP 400): QUALITY_RATE rules need a TASK_TYPE filter",
			Body:       `{"message":"QUALITY_RATE rules need a TASK_TYPE filter"}`,
		}},
		{"403 naming quality_rate", &rerrors.APIError{
			StatusCode: http.StatusForbidden,
			Message:    "Access denied. quality_rate",
			Body:       `{"message":"quality_rate"}`,
		}},
		{"500 naming quality_rate", &rerrors.APIError{
			StatusCode: http.StatusInternalServerError,
			Message:    "Revenium API error. quality_rate",
			Body:       `{"message":"quality_rate"}`,
		}},
		{"network error", fmt.Errorf("dial tcp 127.0.0.1:1: connect: connection refused (quality_rate)")},
	}
	for _, tc := range unchanged {
		t.Run("unchanged/"+tc.name, func(t *testing.T) {
			got := explainQualityRatePrerequisite(tc.err, "probe")
			if tc.err == nil {
				assert.Nil(t, got)
				return
			}
			assert.Same(t, tc.err, got, "an unrecognised error must be returned as the identical value")
		})
	}

	hinted := []struct {
		name       string
		err        error
		status     int
		body       string
		wantPrefix string
	}{
		{
			name: "422 naming quality_rate in the message",
			err: &rerrors.APIError{
				StatusCode: http.StatusUnprocessableEntity,
				Message:    "Request failed (HTTP 422): " + qualityRateRejection,
				Body:       `{"message":"x"}`,
			},
			status:     http.StatusUnprocessableEntity,
			body:       `{"message":"x"}`,
			wantPrefix: "Request failed (HTTP 422): " + qualityRateRejection,
		},
		{
			name: "400 naming quality_rate only in the body",
			err: &rerrors.APIError{
				StatusCode: http.StatusBadRequest,
				Message:    "Request failed (HTTP 400).",
				Body:       `{"error":"declare a PER_JOB 'quality_rate' metric"}`,
			},
			status:     http.StatusBadRequest,
			body:       `{"error":"declare a PER_JOB 'quality_rate' metric"}`,
			wantPrefix: "Request failed (HTTP 400).",
		},
		{
			name: "wrapped 400 keeps the wrapper text",
			err: fmt.Errorf("create: %w", &rerrors.APIError{
				StatusCode: http.StatusBadRequest,
				Message:    "Request failed (HTTP 400): " + qualityRateRejection,
				Body:       `{"message":"x"}`,
			}),
			status:     http.StatusBadRequest,
			body:       `{"message":"x"}`,
			wantPrefix: "create: Request failed (HTTP 400): " + qualityRateRejection,
		},
	}
	for _, tc := range hinted {
		t.Run("hinted/"+tc.name, func(t *testing.T) {
			got := explainQualityRatePrerequisite(tc.err, "probe")
			var apiErr *rerrors.APIError
			require.True(t, stderrors.As(got, &apiErr), "got %T", got)
			assert.Equal(t, tc.status, apiErr.StatusCode)
			assert.Equal(t, tc.body, apiErr.Body)
			assert.Equal(t, rerrors.ExitValidation, rerrors.ExitCodeFor(got))
			assert.True(t, strings.HasPrefix(apiErr.Message, tc.wantPrefix+"\n\n"),
				"the original text must lead, then a blank line: %q", apiErr.Message)
			for _, want := range qualityRateRemedy {
				assert.Contains(t, apiErr.Message, want)
			}
		})
	}
}

// TestGuardrailHelpNamesQualityRatePrerequisite pins that --help tells the
// operator about the prerequisite, and the command that satisfies it, before
// they run into the rejection.
func TestGuardrailHelpNamesQualityRatePrerequisite(t *testing.T) {
	set, _, err := Cmd.Find([]string{"types", "guardrail", "set"})
	require.NoError(t, err)
	assert.Contains(t, set.Long, "declare a quality_rate metric with resolution PER_JOB")
	assert.Contains(t, set.Long, "revenium jobs types economics get")
	assert.Contains(t, set.Long, "revenium jobs types economics set")

	parent, _, err := Cmd.Find([]string{"types", "guardrail"})
	require.NoError(t, err)
	assert.Contains(t, parent.Long, "declare a quality_rate metric with resolution PER_JOB")
	assert.Contains(t, parent.Long, "revenium jobs types economics set")
}

// TestGuardrailSetDryRunNamesQualityRatePrerequisite pins that the create
// preview names the prerequisite on stderr while still issuing zero requests.
func TestGuardrailSetDryRunNamesQualityRatePrerequisite(t *testing.T) {
	resetGuardrailSetFlags(t)
	setRootFlag(t, "dry-run", "true")

	var counter requestCounter
	srv := newStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		counter.inc()
		assert.Fail(t, "--dry-run must not issue any request", "%s %s", r.Method, r.URL.Path)
	})

	var stdout, stderr bytes.Buffer
	cmd.APIClient = stubClient(srv.URL, "team-33")
	cmd.Output = output.NewWithWriter(&stdout, &stdout, false, false)

	err := execJobs(&stderr, "types", "guardrail", "set", "claim-review", "--min-quality", "0.95")

	require.NoError(t, err)
	assert.Equal(t, 0, counter.count(), "--dry-run must not issue any request")
	assert.Contains(t, stderr.String(), "declare a quality_rate metric with resolution PER_JOB")
	assert.Contains(t, stderr.String(), "revenium jobs types economics get claim-review")
}
