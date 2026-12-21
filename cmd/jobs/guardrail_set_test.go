package jobs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// guardrailSetFlagNames are the seven `guardrail set` flags.
var guardrailSetFlagNames = []string{
	"min-quality", "min-samples", "period", "notify", "name", "enabled",
	"allow-other-quality-rules",
}

// resetGuardrailSetFlags restores `guardrail set`'s flags to their defaults
// and clears their Changed bits.
//
// initGuardrail() builds the command once, at package initialization, so every
// test drives the same object and inherits whatever the previous test left —
// a --min-samples set earlier would still read as Changed here (Pitfall 3).
//
// A slice flag is reset through pflag.SliceValue.Replace: Set on a
// StringSlice appends after its first call and parses the "[]" DefValue as a
// literal value, so Set(fl.DefValue) would leave a stray "[]" address behind.
func resetGuardrailSetFlags(t *testing.T) {
	t.Helper()
	c, _, err := Cmd.Find([]string{"types", "guardrail", "set"})
	require.NoError(t, err)
	for _, name := range guardrailSetFlagNames {
		fl := c.Flags().Lookup(name)
		require.NotNil(t, fl, "flag --%s must be registered", name)
		if sv, ok := fl.Value.(pflag.SliceValue); ok {
			require.NoError(t, sv.Replace([]string{}))
		} else {
			require.NoError(t, fl.Value.Set(fl.DefValue))
		}
		fl.Changed = false
	}
}

// anomalyRule hand-builds an EntityModelAIAnomalyResource_Read-shaped rule
// that is jobType's guardrail, with overrides applied last (a nil override
// value sets the key to JSON null). D-27-12: hand-built, never decoded from
// the spec cache.
func anomalyRule(id, jobType string, overrides map[string]interface{}) map[string]interface{} {
	rule := map[string]interface{}{
		"id":                    id,
		"name":                  "Quality guardrail: " + jobType,
		"label":                 "Quality guardrail: " + jobType,
		"resourceType":          "AI_ANOMALY",
		"metricType":            "QUALITY_RATE",
		"alertType":             "THRESHOLD",
		"operatorType":          "LESS_THAN",
		"threshold":             rateToThreshold(0.95),
		"periodDuration":        "ONE_HOUR",
		"enabled":               true,
		"firing":                false,
		"minSampleCount":        30,
		"notificationAddresses": []interface{}{},
		"slackConfigurations":   []interface{}{},
		"webhookConfigurations": []interface{}{},
		"filters": []interface{}{
			map[string]interface{}{
				"dimension": "TASK_TYPE",
				"operator":  "IS",
				"value":     jobType,
				"values":    nil,
			},
		},
		"team":    map[string]interface{}{"id": "team-33"},
		"created": "2026-11-03T12:00:00Z",
		"_links": map[string]interface{}{
			"self": map[string]interface{}{"href": "https://api.example/v2/api/sources/ai/anomaly/" + id},
		},
	}
	for k, v := range overrides {
		rule[k] = v
	}
	return rule
}

// pagedAnomalies returns one page of the anomaly list's HATEOAS envelope, with
// items under _embedded.aIAnomalyResourceList. _embedded is omitted when there
// are no items, as Spring does.
func pagedAnomalies(page, totalPages int, items ...map[string]interface{}) string {
	env := map[string]interface{}{
		"page": map[string]interface{}{
			"size":          100,
			"totalElements": len(items),
			"totalPages":    totalPages,
			"number":        page,
		},
	}
	if len(items) > 0 {
		list := make([]interface{}, len(items))
		for i, it := range items {
			list[i] = it
		}
		env["_embedded"] = map[string]interface{}{"aIAnomalyResourceList": list}
	}
	b, err := json.Marshal(env)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// guardrailRequest is one request the stub observed.
type guardrailRequest struct {
	method      string
	path        string
	escapedPath string
	query       map[string]string
	body        map[string]interface{}
}

// guardrailStub serves an anomaly list (one page per GET, by `page`) and a
// 201 to POST, recording every request.
type guardrailStub struct {
	mu       sync.Mutex
	requests []guardrailRequest
}

func (s *guardrailStub) handler(t *testing.T, pages []string, created map[string]interface{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req := guardrailRequest{
			method: r.Method,
			path:   r.URL.Path,
			query: map[string]string{
				"teamId": r.URL.Query().Get("teamId"),
				"page":   r.URL.Query().Get("page"),
				"size":   r.URL.Query().Get("size"),
			},
		}
		if r.Method == http.MethodPost {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req.body))
		}
		s.mu.Lock()
		s.requests = append(s.requests, req)
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			var n int
			_, _ = fmt.Sscanf(r.URL.Query().Get("page"), "%d", &n)
			if n < len(pages) {
				fmt.Fprint(w, pages[n])
				return
			}
			fmt.Fprint(w, pagedAnomalies(n, len(pages)))
		case http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			b, _ := json.Marshal(created)
			_, _ = w.Write(b)
		default:
			assert.Fail(t, "unexpected method", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *guardrailStub) all() []guardrailRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]guardrailRequest{}, s.requests...)
}

func (s *guardrailStub) count(method string) int {
	n := 0
	for _, r := range s.all() {
		if r.method == method {
			n++
		}
	}
	return n
}

// TestGuardrailSetCreates is SC1's create half: a team with no matching rule
// gets one paginated GET and exactly one POST whose body is the literal
// guardrail.
func TestGuardrailSetCreates(t *testing.T) {
	resetGuardrailSetFlags(t)

	stub := &guardrailStub{}
	created := anomalyRule("rule-new", "claim-review", nil)
	srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, created))

	var stdout, stderr bytes.Buffer
	cmd.APIClient = stubClient(srv.URL, "team-33")
	cmd.Output = output.NewWithWriter(&stdout, &stdout, false, false)

	err := execJobs(&stderr, "types", "guardrail", "set", "claim-review",
		"--min-quality", "0.95", "--min-samples", "30")
	require.NoError(t, err, "stdout: %s\nstderr: %s", stdout.String(), stderr.String())

	reqs := stub.all()
	require.Len(t, reqs, 2, "one lookup GET then one POST")

	get := reqs[0]
	assert.Equal(t, http.MethodGet, get.method)
	assert.Equal(t, "/v2/api/sources/ai/anomaly", get.path)
	assert.Equal(t, "team-33", get.query["teamId"])
	assert.Equal(t, "0", get.query["page"])
	assert.Equal(t, "100", get.query["size"])

	post := reqs[1]
	assert.Equal(t, http.MethodPost, post.method)
	assert.Equal(t, "/v2/api/sources/ai/anomaly", post.path)
	assert.Equal(t, "team-33", post.query["teamId"])

	// The decoded body must equal the literal exactly — no extra key and
	// none missing. isPercentage in particular is absent: the recorded unit
	// decision sends the threshold as a percent with the key omitted.
	want := map[string]interface{}{
		"name":                  "Quality guardrail: claim-review",
		"alertType":             "THRESHOLD",
		"metricType":            "QUALITY_RATE",
		"operatorType":          "LESS_THAN",
		"threshold":             float64(95),
		"periodDuration":        "ONE_HOUR",
		"enabled":               true,
		"firing":                false,
		"teamId":                "team-33",
		"notificationAddresses": []interface{}{},
		"slackConfigurations":   []interface{}{},
		"webhookConfigurations": []interface{}{},
		"minSampleCount":        float64(30),
		"filters": []interface{}{
			map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
		},
	}
	assert.Equal(t, want, post.body)

	assert.Contains(t, stdout.String(), "rule-new", "the table must show the created id")
	assert.Contains(t, stdout.String(), "0.95 (95%)")
	assert.NotContains(t, stderr.String(), "one-sample floor",
		"--min-samples was given, so no floor note")
}

// TestGuardrailSetDryRunMakesNoRequest pins D-33-16: --dry-run issues zero
// requests, the lookup GET included, renders the create body and says on
// stderr that the lookup was skipped.
func TestGuardrailSetDryRunMakesNoRequest(t *testing.T) {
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

	assert.Equal(t, 0, counter.count(), "--dry-run must not issue any request")
	require.NoError(t, err)
	assert.Contains(t, stdout.String(), "Dry run: create quality guardrail")
	assert.Contains(t, stdout.String(), "/v2/api/sources/ai/anomaly")
	assert.Contains(t, stderr.String(), "skipped the guardrail lookup")
	assert.Contains(t, stderr.String(), "in which case it refuses without --allow-other-quality-rules")
	assert.Contains(t, stderr.String(), "one-sample floor",
		"no --min-samples, so the floor note is printed")
}

// runGuardrailSet resets the flags, points the client at srvURL with a team and
// runs `jobs types guardrail set` with args, returning combined output.
func runGuardrailSet(t *testing.T, srvURL string, args ...string) (string, error) {
	t.Helper()
	resetGuardrailSetFlags(t)
	var buf bytes.Buffer
	cmd.APIClient = stubClient(srvURL, "team-33")
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)
	err := execJobs(&buf, append([]string{"types", "guardrail", "set"}, args...)...)
	return buf.String(), err
}

// TestGuardrailSetValidation pins JOBS-21's boundary edges: every refusal
// happens before any HTTP request, and the inclusive bounds create.
func TestGuardrailSetValidation(t *testing.T) {
	refusals := []struct {
		name string
		args []string
		msg  string
	}{
		{"min-quality below 0", []string{"--min-quality=-0.0001"}, "invalid --min-quality"},
		{"min-quality above 1", []string{"--min-quality=1.0001"}, "invalid --min-quality"},
		{"min-quality NaN", []string{"--min-quality=NaN"}, "invalid --min-quality"},
		{"min-quality +Inf", []string{"--min-quality=Inf"}, "invalid --min-quality"},
		{"min-quality -Inf", []string{"--min-quality=-Inf"}, "invalid --min-quality"},
		{"min-samples 0", []string{"--min-quality=0.95", "--min-samples=0"}, "invalid --min-samples"},
		{"min-samples -1", []string{"--min-quality=0.95", "--min-samples=-1"}, "invalid --min-samples"},
		{"min-samples 2147483648", []string{"--min-quality=0.95", "--min-samples=2147483648"}, "invalid --min-samples"},
		{"period DAILYX", []string{"--min-quality=0.95", "--period=DAILYX"}, "invalid --period"},
		// HOUR is the analytics enum's value, not an anomaly period.
		{"period HOUR", []string{"--min-quality=0.95", "--period=HOUR"}, "invalid --period"},
		// The write schema still lists these two, but the platform rejects
		// them for a QUALITY_RATE rule with a 400 naming FIFTEEN_MINUTES as
		// the shortest period it accepts.
		{"period ONE_MINUTE", []string{"--min-quality=0.95", "--period=ONE_MINUTE"}, "shorter than FIFTEEN_MINUTES"},
		{"period FIVE_MINUTES", []string{"--min-quality=0.95", "--period=FIVE_MINUTES"}, "shorter than FIFTEEN_MINUTES"},
		// IN-02: name is required by the write schema, so an empty one is a
		// server 400; it is refused here instead.
		{"name empty", []string{"--min-quality=0.95", "--name="}, "invalid --name"},
		{"name blank", []string{"--min-quality=0.95", "--name=   "}, "invalid --name"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			stub := &guardrailStub{}
			srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, anomalyRule("rule-new", "claim-review", nil)))

			_, err := runGuardrailSet(t, srv.URL, append([]string{"claim-review"}, tc.args...)...)

			assert.Equal(t, 0, len(stub.all()), "a local refusal must issue no request")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.msg)
		})
	}

	accepts := []struct {
		name          string
		args          []string
		wantThreshold float64
		wantSamples   interface{} // nil means the key must be absent
	}{
		{"min-quality 0", []string{"--min-quality=0"}, rateToThreshold(0), nil},
		{"min-quality 1", []string{"--min-quality=1"}, rateToThreshold(1), nil},
		{"min-samples 1", []string{"--min-quality=0.95", "--min-samples=1"}, rateToThreshold(0.95), float64(1)},
		{"min-samples 2147483647", []string{"--min-quality=0.95", "--min-samples=2147483647"}, rateToThreshold(0.95), float64(2147483647)},
		// The shortest period the platform accepts for a QUALITY_RATE rule.
		{"period FIFTEEN_MINUTES", []string{"--min-quality=0.95", "--period=FIFTEEN_MINUTES"}, rateToThreshold(0.95), nil},
	}
	for _, tc := range accepts {
		t.Run(tc.name, func(t *testing.T) {
			stub := &guardrailStub{}
			srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, anomalyRule("rule-new", "claim-review", nil)))

			out, err := runGuardrailSet(t, srv.URL, append([]string{"claim-review"}, tc.args...)...)
			require.NoError(t, err, out)

			assert.Equal(t, 1, stub.count(http.MethodPost), "a legal boundary value must create")
			var post map[string]interface{}
			for _, r := range stub.all() {
				if r.method == http.MethodPost {
					post = r.body
				}
			}
			require.NotNil(t, post)
			assert.Equal(t, tc.wantThreshold, post["threshold"])
			samples, present := post["minSampleCount"]
			if tc.wantSamples == nil {
				assert.False(t, present, "no --min-samples means no minSampleCount key (D-33-07)")
				assert.Contains(t, out, "one-sample floor")
			} else {
				assert.Equal(t, tc.wantSamples, samples)
			}
		})
	}

	t.Run("no match and no --min-quality", func(t *testing.T) {
		stub := &guardrailStub{}
		srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, nil))

		_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-samples=30")

		assert.Equal(t, 1, stub.count(http.MethodGet), "exactly one lookup GET")
		assert.Equal(t, 0, stub.count(http.MethodPost), "nothing to create without --min-quality")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--min-quality is required to create one")
	})

	for _, args := range [][]string{
		{"--min-quality=0.95", "--name="},
		{"--name=   "},
	} {
		t.Run("dry-run refuses "+args[len(args)-1], func(t *testing.T) {
			setRootFlag(t, "dry-run", "true")
			stub := &guardrailStub{}
			srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, nil))

			_, err := runGuardrailSet(t, srv.URL, append([]string{"claim-review"}, args...)...)

			assert.Equal(t, 0, len(stub.all()), "--dry-run must issue no request")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid --name", "the refusal runs before the dry-run branch")
		})
	}

	t.Run("dry-run with no field flags", func(t *testing.T) {
		setRootFlag(t, "dry-run", "true")
		stub := &guardrailStub{}
		srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, nil))

		_, err := runGuardrailSet(t, srv.URL, "claim-review")

		assert.Equal(t, 0, len(stub.all()), "--dry-run must issue no request")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no fields specified to update")
	})
}

// TestGuardrailSetNeverDuplicates pins the SC1 prohibition: when the lookup
// finds one or more matching rules, `guardrail set` never POSTs.
func TestGuardrailSetNeverDuplicates(t *testing.T) {
	// 33-05 replaced 33-03's one-match refusal with the update: the rule is
	// PUT in place and still never duplicated.
	t.Run("one match updates instead of posting", func(t *testing.T) {
		store := newGuardrailStore(anomalyRule("rule-a", "claim-review", nil))
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality=0.9")
		require.NoError(t, err, out)

		assert.Equal(t, 0, store.count(http.MethodPost))
		assert.Equal(t, 1, store.count(http.MethodPut))
		assert.Len(t, store.snapshot(), 1)
	})

	t.Run("two matches refuse and list both in id order", func(t *testing.T) {
		stub := &guardrailStub{}
		srv := newStubServer(t, stub.handler(t, []string{
			pagedAnomalies(0, 1,
				anomalyRule("rule-b", "claim-review", map[string]interface{}{"name": "Second"}),
				anomalyRule("rule-a", "claim-review", map[string]interface{}{"name": "First"})),
		}, nil))

		_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality=0.9")

		assert.Equal(t, 0, stub.count(http.MethodPost))
		require.Error(t, err)
		msg := err.Error()
		assert.Contains(t, msg, `found 2 quality guardrails for job type "claim-review"; refusing to choose one:`)
		assert.Contains(t, msg, "  rule-a  \"First\"\n  rule-b  \"Second\"\n")
		assert.Contains(t, msg, "revenium anomalies delete <id>")
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err),
			"a lookup that matched several guardrails must exit 4, not 1")
	})
}

// anomalyCollectionPath is the anomaly rule collection the guardrail commands
// list and create on.
const anomalyCollectionPath = "/v2/api/sources/ai/anomaly"

// jsonRoundTrip returns v as it reads after a trip over the wire: numbers are
// float64, slices are []interface{}, and nothing aliases v.
func jsonRoundTrip(v map[string]interface{}) map[string]interface{} {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

// guardrailStore is a stateful anomaly endpoint: the list GET serves every
// stored rule, POST appends the posted body as `rule-<n>`, GET by id serves the
// stored rule and PUT replaces it. Every request is recorded with its method,
// decoded and wire-format paths, and decoded body.
//
// Stored rules are read-shaped: the writeOnly `teamId` a write carries becomes
// `team: {id}`, as the server returns it. Every access to the store goes
// through mu, because httptest serves each request on its own goroutine.
type guardrailStore struct {
	mu       sync.Mutex
	rules    []map[string]interface{}
	requests []guardrailRequest
	posted   int
}

func newGuardrailStore(rules ...map[string]interface{}) *guardrailStore {
	s := &guardrailStore{}
	for _, r := range rules {
		s.rules = append(s.rules, jsonRoundTrip(r))
	}
	return s
}

// storedRule turns a write body into the read-shaped rule the store keeps.
func storedRule(body map[string]interface{}, id string) map[string]interface{} {
	rule := jsonRoundTrip(body)
	rule["id"] = id
	if team, ok := rule["teamId"].(string); ok {
		rule["team"] = map[string]interface{}{"id": team}
	}
	delete(rule, "teamId")
	return rule
}

func (s *guardrailStore) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req := guardrailRequest{
			method:      r.Method,
			path:        r.URL.Path,
			escapedPath: r.URL.EscapedPath(),
			query: map[string]string{
				"teamId": r.URL.Query().Get("teamId"),
				"page":   r.URL.Query().Get("page"),
				"size":   r.URL.Query().Get("size"),
			},
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req.body))
		}

		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, req)

		w.Header().Set("Content-Type", "application/json")
		writeJSON := func(status int, v interface{}) {
			w.WriteHeader(status)
			b, _ := json.Marshal(v)
			_, _ = w.Write(b)
		}

		switch {
		case req.escapedPath == anomalyCollectionPath && r.Method == http.MethodGet:
			var n int
			_, _ = fmt.Sscanf(req.query["page"], "%d", &n)
			if n == 0 && len(s.rules) > 0 {
				fmt.Fprint(w, pagedAnomalies(0, 1, s.rules...))
				return
			}
			totalPages := 0
			if len(s.rules) > 0 {
				totalPages = 1
			}
			fmt.Fprint(w, pagedAnomalies(n, totalPages))

		case req.escapedPath == anomalyCollectionPath && r.Method == http.MethodPost:
			s.posted++
			rule := storedRule(req.body, fmt.Sprintf("rule-%d", s.posted))
			s.rules = append(s.rules, rule)
			writeJSON(http.StatusCreated, rule)

		case strings.HasPrefix(req.escapedPath, anomalyCollectionPath+"/"):
			id, err := url.PathUnescape(strings.TrimPrefix(req.escapedPath, anomalyCollectionPath+"/"))
			assert.NoError(t, err)
			idx := -1
			for i, rule := range s.rules {
				if rule["id"] == id {
					idx = i
				}
			}
			if idx < 0 {
				writeJSON(http.StatusNotFound, map[string]interface{}{"message": "not found"})
				return
			}
			switch r.Method {
			case http.MethodGet:
				writeJSON(http.StatusOK, s.rules[idx])
			case http.MethodPut:
				s.rules[idx] = storedRule(req.body, id)
				writeJSON(http.StatusOK, s.rules[idx])
			case http.MethodDelete:
				// 33-06: removing the rule is what lets a second
				// `guardrail delete` find nothing, so idempotency is
				// tested against state rather than a canned answer.
				s.rules = append(s.rules[:idx], s.rules[idx+1:]...)
				w.WriteHeader(http.StatusNoContent)
			default:
				assert.Fail(t, "unexpected method on a rule", "%s %s", r.Method, req.escapedPath)
				w.WriteHeader(http.StatusMethodNotAllowed)
			}

		default:
			assert.Fail(t, "unexpected request", "%s %s", r.Method, req.escapedPath)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func (s *guardrailStore) all() []guardrailRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]guardrailRequest{}, s.requests...)
}

func (s *guardrailStore) count(method string) int {
	n := 0
	for _, r := range s.all() {
		if r.method == method {
			n++
		}
	}
	return n
}

// writes counts every request that could change server state.
func (s *guardrailStore) writes() int {
	return s.count(http.MethodPost) + s.count(http.MethodPut) +
		s.count(http.MethodPatch) + s.count(http.MethodDelete)
}

// snapshot returns a copy of every stored rule.
func (s *guardrailStore) snapshot() []map[string]interface{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]interface{}, len(s.rules))
	for i, r := range s.rules {
		out[i] = jsonRoundTrip(r)
	}
	return out
}

// lastBody returns the body of the last request with method.
func (s *guardrailStore) lastBody(method string) map[string]interface{} {
	var body map[string]interface{}
	for _, r := range s.all() {
		if r.method == method {
			body = r.body
		}
	}
	return body
}

// TestGuardrailSetUpdates is SC1's second half and SC3's guardrail half: with
// one matching rule, `set` issues the list GET, then DoUpdate's GET and PUT on
// that rule, and no POST. Only --min-quality changes; every other field —
// filters and minSampleCount included — goes back exactly as the GET returned
// it, and teamId is the configured team.
func TestGuardrailSetUpdates(t *testing.T) {
	rule := anomalyRule("rule-1", "claim-review", map[string]interface{}{
		"name":                  "Custom name",
		"notificationAddresses": []interface{}{"ops@example.com"},
		"periodDuration":        "ONE_HOUR",
		"minSampleCount":        30,
		"team":                  map[string]interface{}{"id": "team-33"},
	})
	store := newGuardrailStore(rule)
	srv := newStubServer(t, store.handler(t))

	out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
	require.NoError(t, err, out)

	reqs := store.all()
	require.Len(t, reqs, 3, "list GET, then GET and PUT on the rule")
	assert.Equal(t, http.MethodGet, reqs[0].method)
	assert.Equal(t, anomalyCollectionPath, reqs[0].escapedPath)
	assert.Equal(t, "team-33", reqs[0].query["teamId"], "the lookup is team-scoped")
	assert.Equal(t, http.MethodGet, reqs[1].method)
	assert.Equal(t, anomalyCollectionPath+"/rule-1", reqs[1].escapedPath)
	assert.Equal(t, http.MethodPut, reqs[2].method)
	assert.Equal(t, anomalyCollectionPath+"/rule-1", reqs[2].escapedPath)
	assert.Equal(t, 0, store.count(http.MethodPost), "an update must never POST")

	put := reqs[2].body
	got := jsonRoundTrip(rule)
	assert.Equal(t, rateToThreshold(0.9), put["threshold"])
	for _, k := range []string{
		"filters", "minSampleCount", "periodDuration", "notificationAddresses",
		"name", "enabled", "metricType", "operatorType", "alertType",
	} {
		assert.Equal(t, got[k], put[k], "%s must go back exactly as the GET returned it", k)
	}
	assert.Equal(t, "team-33", put["teamId"])
	_, sentUnit := put["isPercentage"]
	assert.False(t, sentUnit,
		"the recorded unit decision omits isPercentage, so a --min-quality update must not add it")

	// No key is invented beyond the flat teamId: the PUT is the GET document
	// plus the overlay.
	for k := range put {
		if k == "teamId" {
			continue
		}
		_, inGet := got[k]
		assert.True(t, inGet, "PUT key %q is not in the GET document", k)
	}

	assert.Contains(t, out, "rule-1")
	assert.Contains(t, out, "0.9 (90%)")
	assert.Len(t, store.snapshot(), 1, "still exactly one rule")
}

// TestGuardrailSetUpdateKeepsUnpassedFlagDefaults pins that a flag's DEFAULT
// never reaches the update: --period defaults to ONE_HOUR and --enabled to
// true, and a rule stored with SEVEN_DAYS and enabled false keeps both when
// neither flag is passed.
func TestGuardrailSetUpdateKeepsUnpassedFlagDefaults(t *testing.T) {
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", map[string]interface{}{
		"periodDuration": "SEVEN_DAYS",
		"enabled":        false,
	}))
	srv := newStubServer(t, store.handler(t))

	out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
	require.NoError(t, err, out)

	put := store.lastBody(http.MethodPut)
	require.NotNil(t, put)
	assert.Equal(t, "SEVEN_DAYS", put["periodDuration"])
	assert.Equal(t, false, put["enabled"])
	assert.Equal(t, "Quality guardrail: claim-review", put["name"])
	assert.Equal(t, []interface{}{}, put["notificationAddresses"])
}

// TestGuardrailSetUpdateEnabledOnly: --enabled=false alone disables the rule
// and leaves its threshold as stored.
func TestGuardrailSetUpdateEnabledOnly(t *testing.T) {
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	out, err := runGuardrailSet(t, srv.URL, "claim-review", "--enabled=false")
	require.NoError(t, err, out)

	put := store.lastBody(http.MethodPut)
	require.NotNil(t, put)
	assert.Equal(t, false, put["enabled"])
	assert.Equal(t, rateToThreshold(0.95), put["threshold"], "the stored threshold is kept")
	assert.Equal(t, 0, store.count(http.MethodPost))
}

// TestGuardrailSetUpdateInjectsConfiguredTeam pins RESEARCH Pitfall 2: a GET
// whose `team` is null gives DoUpdate nothing to flatten, so the PUT's teamId
// comes from the configured team — safe because the rule was found by a list
// scoped to that team.
func TestGuardrailSetUpdateInjectsConfiguredTeam(t *testing.T) {
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", map[string]interface{}{"team": nil}))
	srv := newStubServer(t, store.handler(t))

	out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
	require.NoError(t, err, out)

	put := store.lastBody(http.MethodPut)
	require.NotNil(t, put)
	assert.Equal(t, "team-33", put["teamId"])
}

// TestGuardrailSetNoFieldsOnUpdate: one match and no field flag refuses after
// the lookup, before any GET or PUT on the rule.
func TestGuardrailSetNoFieldsOnUpdate(t *testing.T) {
	store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	_, err := runGuardrailSet(t, srv.URL, "claim-review")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no fields specified to update")
	reqs := store.all()
	require.Len(t, reqs, 1, "only the lookup GET")
	assert.Equal(t, http.MethodGet, reqs[0].method)
	assert.Equal(t, anomalyCollectionPath, reqs[0].escapedPath)
}

// TestGuardrailSetUpdateEscapesRuleID: the rule id is a path segment, so a "/"
// in it travels as %2F on both the GET and the PUT.
func TestGuardrailSetUpdateEscapesRuleID(t *testing.T) {
	store := newGuardrailStore(anomalyRule("rule/1", "claim-review", nil))
	srv := newStubServer(t, store.handler(t))

	out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
	require.NoError(t, err, out)

	var rulePaths []string
	for _, r := range store.all() {
		if r.escapedPath != anomalyCollectionPath {
			rulePaths = append(rulePaths, r.method+" "+r.escapedPath)
		}
	}
	assert.Equal(t, []string{
		"GET " + anomalyCollectionPath + "/rule%2F1",
		"PUT " + anomalyCollectionPath + "/rule%2F1",
	}, rulePaths)
}

// TestGuardrailSetDryRunWithoutMinQuality pins D-33-16's update form: with no
// --min-quality, --dry-run renders the update overlay against a placeholder id
// path, says why on stderr, and issues zero requests.
func TestGuardrailSetDryRunWithoutMinQuality(t *testing.T) {
	resetGuardrailSetFlags(t)
	setRootFlag(t, "dry-run", "true")

	var counter requestCounter
	srv := newStubServer(t, func(w http.ResponseWriter, r *http.Request) {
		counter.inc()
		assert.Fail(t, "--dry-run must not issue any request", "%s %s", r.Method, r.URL.Path)
	})

	var stdout, stderr bytes.Buffer
	cmd.APIClient = stubClient(srv.URL, "team-33")
	cmd.Output = output.NewWithWriter(&stdout, &stdout, true, false)

	err := execJobs(&stderr, "types", "guardrail", "set", "claim-review", "--min-samples", "40")
	require.NoError(t, err, "stdout: %s\nstderr: %s", stdout.String(), stderr.String())
	assert.Equal(t, 0, counter.count(), "--dry-run must not issue any request")

	var doc map[string]interface{}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &doc), stdout.String())
	assert.Equal(t, true, doc["dry_run"])
	assert.Equal(t, "update", doc["action"])
	assert.Equal(t, "quality guardrail", doc["resource"])
	assert.Equal(t, "/v2/api/sources/ai/anomaly/{id?}", doc["path"])
	assert.Equal(t, map[string]interface{}{"teamId": "team-33", "minSampleCount": float64(40)}, doc["body"])

	assert.Contains(t, stderr.String(), "skipped the guardrail lookup")
	assert.Contains(t, stderr.String(), "keeps every field not shown")
	assert.Contains(t, stderr.String(), "needs --min-quality to create one")
}

// lineOf returns the index of the first line of s containing sub, or -1.
func lineOf(s, sub string) int {
	for i, line := range strings.Split(s, "\n") {
		if strings.Contains(line, sub) {
			return i
		}
	}
	return -1
}

// TestGuardrailSetRefusesAmbiguous is JOBS-21's ordering edge and the evidence
// for its concurrency edge. Two concurrent creates for a type with no
// guardrail can each see zero matches and POST — the spec offers no
// server-side uniqueness or lock — leaving two matching rules. This is how
// they surface: every later `set` refuses, lists both by id ascending
// whatever order the server returned them in, says how to get back to one,
// and writes nothing.
func TestGuardrailSetRefusesAmbiguous(t *testing.T) {
	store := newGuardrailStore(
		anomalyRule("rule-b", "claim-review", map[string]interface{}{"name": "B"}),
		anomalyRule("rule-a", "claim-review", map[string]interface{}{"name": "A"}),
	)
	srv := newStubServer(t, store.handler(t))

	_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")

	require.Error(t, err)
	msg := err.Error()
	assert.Contains(t, msg, "found 2 quality guardrails")
	a, b := lineOf(msg, "rule-a"), lineOf(msg, "rule-b")
	require.NotEqual(t, -1, a, msg)
	require.NotEqual(t, -1, b, msg)
	assert.Less(t, a, b, "rule-a must be listed before rule-b, though the server returned rule-b first")
	assert.Contains(t, msg, `rule-a  "A"`)
	assert.Contains(t, msg, `rule-b  "B"`)
	assert.Contains(t, msg, "revenium anomalies update")
	assert.Contains(t, msg, "revenium anomalies delete")

	assert.Equal(t, 0, store.count(http.MethodPost))
	assert.Equal(t, 0, store.count(http.MethodPut))
	assert.Equal(t, 0, store.count(http.MethodDelete))
	assert.Len(t, store.all(), 1, "only the lookup GET; not even a GET on either rule")
}

// TestGuardrailRefusalEscapesServerNames pins that the two-or-more refusal
// cannot be forged by server-controlled text. Rule names are console-editable
// and ids come from the server, and the operator copies ids out of this
// listing into `revenium anomalies update|delete <id>`. A name carrying a
// newline must not add a listing line, and an ESC byte in a name or an id must
// never reach the terminal raw.
func TestGuardrailRefusalEscapesServerNames(t *testing.T) {
	const (
		forgedName = "evil\n  rule-x  forged"
		escName    = "red\x1b[31mtext"
		escID      = "rule-\x1b[2Jz"
	)
	store := newGuardrailStore(
		anomalyRule("rule-a", "claim-review", map[string]interface{}{"name": forgedName}),
		anomalyRule(escID, "claim-review", map[string]interface{}{"name": escName}),
	)
	srv := newStubServer(t, store.handler(t))

	_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")

	require.Error(t, err)
	msg := err.Error()
	lines := strings.Split(msg, "\n")
	assert.Len(t, lines, 2+2, "header, one line per rule, footer:\n%s", msg)
	for _, line := range lines {
		assert.False(t, strings.HasPrefix(line, "  rule-x"), "forged listing line: %q", line)
	}
	assert.Contains(t, msg, `  rule-a  "evil\n  rule-x  forged"`)
	assert.Contains(t, msg, `  "rule-\x1b[2Jz"  "red\x1b[31mtext"`)
	assert.NotContains(t, msg, "\x1b", "no raw ESC byte may reach the terminal")

	assert.Equal(t, 0, store.count(http.MethodPost))
	assert.Equal(t, 0, store.count(http.MethodPut))
	assert.Equal(t, 0, store.count(http.MethodDelete))
}

// TestGuardrailSetTwiceKeepsOneRule is JOBS-21's idempotency edge and SC1 end
// to end against a stateful stub: the first run creates, the second updates
// the rule the first created, and the store holds exactly one rule whose
// scope and sample floor survived the second run.
func TestGuardrailSetTwiceKeepsOneRule(t *testing.T) {
	store := newGuardrailStore()
	srv := newStubServer(t, store.handler(t))

	// runGuardrailSet resets the flags before each run, so the first run's
	// --min-samples is not still Changed during the second (Pitfall 3).
	out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.95", "--min-samples", "30")
	require.NoError(t, err, out)
	first := store.snapshot()
	require.Len(t, first, 1)

	out, err = runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
	require.NoError(t, err, out)

	rules := store.snapshot()
	require.Len(t, rules, 1, "a second run must update, never add")
	assert.Equal(t, 1, store.count(http.MethodPost), "exactly one POST across both runs")
	assert.Equal(t, 1, store.count(http.MethodPut), "exactly one PUT across both runs")

	rule := rules[0]
	assert.Equal(t, "rule-1", rule["id"])
	assert.Equal(t, rateToThreshold(0.9), rule["threshold"])
	assert.Equal(t, first[0]["filters"], rule["filters"], "the TASK_TYPE scope is unchanged")
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
	}, rule["filters"])
	assert.Equal(t, float64(30), rule["minSampleCount"], "the first run's sample floor is kept")
	assert.True(t, isGuardrailFor(rule, "claim-review"), "the updated rule is still the type's guardrail")
}

// TestGuardrailSetIssuesAtMostOneWrite is JOBS-21's concurrency edge at the
// single-run level: create is one POST, update is one PUT, never both, and a
// run that meets two matches writes nothing.
func TestGuardrailSetIssuesAtMostOneWrite(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		store := newGuardrailStore()
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
		require.NoError(t, err, out)

		assert.Equal(t, 1, store.writes())
		assert.Equal(t, 1, store.count(http.MethodPost))
	})

	t.Run("update", func(t *testing.T) {
		store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9", "--min-samples", "40")
		require.NoError(t, err, out)

		assert.Equal(t, 1, store.writes())
		assert.Equal(t, 1, store.count(http.MethodPut))
	})

	t.Run("two matches", func(t *testing.T) {
		store := newGuardrailStore(
			anomalyRule("rule-1", "claim-review", nil),
			anomalyRule("rule-2", "claim-review", nil),
		)
		srv := newStubServer(t, store.handler(t))

		_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
		require.Error(t, err)

		assert.Equal(t, 0, store.writes())
	})
}

// TestGuardrailSetCreatedRuleMatchesPredicate pins the 33-03 assumption-delta
// invariant: every rule `set` creates is found again by isGuardrailFor for its
// own type and for no other — including a type with a "/" and one differing
// only in case.
func TestGuardrailSetCreatedRuleMatchesPredicate(t *testing.T) {
	types := []string{"claim-review", "acme/review", "Claim-Review"}
	for _, jobType := range types {
		t.Run(jobType, func(t *testing.T) {
			store := newGuardrailStore()
			srv := newStubServer(t, store.handler(t))

			out, err := runGuardrailSet(t, srv.URL, jobType, "--min-quality", "0.9")
			require.NoError(t, err, out)

			post := store.lastBody(http.MethodPost)
			require.NotNil(t, post)
			assert.True(t, isGuardrailFor(post, jobType), "the created rule must match its own type")
			assert.False(t, isNearGuardrailFor(post, jobType), "the created rule must not be a near-miss of its own type")
			for _, other := range types {
				if other != jobType {
					assert.False(t, isGuardrailFor(post, other), "the rule for %q must not match %q", jobType, other)
				}
			}
		})
	}
}

// TestGuardrailSetMinQualityZeroNote pins IN-01: --min-quality 0 is inside
// the documented [0, 1] range, so it still creates the rule as before, but a
// floor of 0 never fires and the operator is told so once, with or without
// --dry-run.
func TestGuardrailSetMinQualityZeroNote(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		stub := &guardrailStub{}
		srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, anomalyRule("rule-new", "claim-review", nil)))

		out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0")
		require.NoError(t, err, out)

		assert.Equal(t, 1, stub.count(http.MethodPost), "a floor of 0 still creates")
		var post map[string]interface{}
		for _, r := range stub.all() {
			if r.method == http.MethodPost {
				post = r.body
			}
		}
		require.NotNil(t, post)
		assert.Equal(t, rateToThreshold(0), post["threshold"])
		assert.Equal(t, 1, strings.Count(out, "never fires"), out)
		assert.Contains(t, out, "--enabled=false")
	})

	t.Run("dry-run", func(t *testing.T) {
		setRootFlag(t, "dry-run", "true")
		stub := &guardrailStub{}
		srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, nil))

		out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0")
		require.NoError(t, err, out)

		assert.Equal(t, 0, len(stub.all()), "--dry-run must issue no request")
		assert.Equal(t, 1, strings.Count(out, "never fires"), out)
	})

	t.Run("no note for a floor above 0", func(t *testing.T) {
		stub := &guardrailStub{}
		srv := newStubServer(t, stub.handler(t, []string{pagedAnomalies(0, 0)}, anomalyRule("rule-new", "claim-review", nil)))

		out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.01")
		require.NoError(t, err, out)
		assert.NotContains(t, out, "never fires")
	})
}

// TestGuardrailSetUpdateNotesExtraScope pins WR-02 on the update path: when
// the guardrail `set` edits also filters on another dimension, the PUT keeps
// every filter and the output names the extra scope; a TASK_TYPE-only rule
// gets no note.
func TestGuardrailSetUpdateNotesExtraScope(t *testing.T) {
	t.Run("extra scope", func(t *testing.T) {
		rule := extraScopeRule("rule-1", "gpt-4o")
		store := newGuardrailStore(rule)
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
		require.NoError(t, err, out)

		assert.Equal(t, 1, store.count(http.MethodPut), "one PUT")
		assert.Equal(t, 0, store.count(http.MethodPost), "never a create")
		assert.Equal(t, jsonRoundTrip(rule)["filters"], store.lastBody(http.MethodPut)["filters"],
			"the PUT keeps both filters")
		assert.Contains(t, out, `also scoped by "MODEL IS gpt-4o"`)
		assert.Equal(t, 1, strings.Count(out, "also scoped by"), out)
	})

	t.Run("TASK_TYPE only", func(t *testing.T) {
		store := newGuardrailStore(anomalyRule("rule-1", "claim-review", nil))
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
		require.NoError(t, err, out)

		assert.Equal(t, 1, store.count(http.MethodPut), "one PUT")
		assert.NotContains(t, out, "also scoped by")
	})
}

// The near-miss refusal's last line is nearMissFooterPrefix, then one of two
// middles, then nearMissFooterSuffix, with no newline between them.
const (
	nearMissFooterPrefix = "These commands treat as the guardrail only alert type THRESHOLD, operator LESS_THAN and one TASK_TYPE IS <type> filter. "
	nearMissFooterSuffix = "Remove a rule above with 'revenium anomalies delete <id>', or keep it and add the guardrail anyway with --allow-other-quality-rules, " +
		"or by hand with 'revenium anomalies create --name <name> --metric-type QUALITY_RATE --operator-type LESS_THAN --filter TASK_TYPE:IS:<type> --period ONE_HOUR --threshold <percent>' (95 = 95%); " +
		"either way both rules can alert on the same low quality."
)

// nearMissFooterNoInPlace is the last line of the near-miss refusal when no
// listed rule can be made the guardrail with `anomalies update`.
const nearMissFooterNoInPlace = nearMissFooterPrefix +
	"No rule above can be made the guardrail in place: 'revenium anomalies update' cannot change a rule's alert type or operator, " +
	"and its --filter replaces the whole filter list, so it would drop a filter on another dimension. " +
	nearMissFooterSuffix

// nearMissFooterInPlace is the last line of the near-miss refusal when ids, in
// listing order, are the listed rules `anomalies update` can make the
// guardrail. The sentence names one id alone, two joined by " and ", and three
// or more joined by ", " with " and " before the last.
func nearMissFooterInPlace(ids ...string) string {
	joined := ids[len(ids)-1]
	if len(ids) > 1 {
		joined = strings.Join(ids[:len(ids)-1], ", ") + " and " + joined
	}
	return nearMissFooterPrefix +
		"Only " + joined + " can be made the guardrail in place, with " +
		"'revenium anomalies update <id> --filter TASK_TYPE:IS:<type>' (this replaces the rule's whole filter list). " +
		nearMissFooterSuffix
}

// inPlaceUpdateCommand is the in-place conversion the refusal offers only for
// a rule it cannot widen.
const inPlaceUpdateCommand = "revenium anomalies update <id> --filter"

// TestConvertibleInPlace pins which rules `anomalies update <id> --filter
// TASK_TYPE:IS:<type>` makes the guardrail without changing anything else:
// THRESHOLD, LESS_THAN, and no filter on a dimension other than TASK_TYPE.
func TestConvertibleInPlace(t *testing.T) {
	const jobType = "claim-review"
	modelIn := map[string]interface{}{
		"dimension": "MODEL", "operator": "IN", "value": nil, "values": []interface{}{"gpt-4o"},
	}
	filtersAbsent := anomalyRule("rule-1", jobType, nil)
	delete(filtersAbsent, "filters")
	alertAbsent := anomalyRule("rule-1", jobType, nil)
	delete(alertAbsent, "alertType")

	tests := []struct {
		name string
		rule map[string]interface{}
		want bool
	}{
		{"TASK_TYPE IN one value", anomalyRule("rule-1", jobType, map[string]interface{}{
			"filters": taskTypeIn([]interface{}{jobType}),
		}), true},
		{"TASK_TYPE IS", anomalyRule("rule-1", jobType, nil), true},
		{"filters absent", filtersAbsent, true},
		{"TASK_TYPE IN plus MODEL IN", anomalyRule("rule-1", jobType, map[string]interface{}{
			"filters": append(taskTypeIn([]interface{}{jobType}), modelIn),
		}), false},
		{"LESS_THAN_OR_EQUAL_TO", nearMissRule("rule-1", jobType, nil), false},
		{"operatorType null", anomalyRule("rule-1", jobType, map[string]interface{}{"operatorType": nil}), false},
		{"alertType absent", alertAbsent, false},
		{"non-object filter element", anomalyRule("rule-1", jobType, map[string]interface{}{
			"filters": append(taskTypeIn([]interface{}{jobType}), "TASK_TYPE"),
		}), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, convertibleInPlace(tc.rule))
		})
	}
}

// TestGuardrailSetRefusesBesideNearMiss pins WR-01's set half: with no
// guardrail but a QUALITY_RATE floor rule scoped to the type alone, `set`
// refuses after the one list GET, lists only the floor rules with their shape,
// names every way forward (delete, the override, the hand-built create and,
// only for a rule it converts without changing anything else, the in-place
// update), and writes nothing, however often it is run.
func TestGuardrailSetRefusesBesideNearMiss(t *testing.T) {
	const oneHeader = `job type "claim-review" has no quality guardrail, but 1 other QUALITY_RATE floor rule is scoped to it alone; refusing to add a guardrail beside it:`

	alertAbsent := anomalyRule("rule-n", "claim-review", nil)
	delete(alertAbsent, "alertType")

	modelScoped := anomalyRule("rule-n", "claim-review", map[string]interface{}{
		"filters": append(taskTypeIn([]interface{}{"claim-review"}), map[string]interface{}{
			"dimension": "MODEL", "operator": "IN", "value": nil, "values": []interface{}{"gpt-4o"},
		}),
	})

	shapes := []struct {
		name    string
		rule    map[string]interface{}
		line    string
		footer  string
		inPlace bool
	}{
		{"LESS_THAN_OR_EQUAL_TO", nearMissRule("rule-n", "claim-review", nil),
			`  rule-n  "Quality guardrail: claim-review"  alert type "THRESHOLD", operator "LESS_THAN_OR_EQUAL_TO", filters "TASK_TYPE IS claim-review"`,
			nearMissFooterNoInPlace, false},
		{"operatorType null", anomalyRule("rule-n", "claim-review", map[string]interface{}{"operatorType": nil}),
			`  rule-n  "Quality guardrail: claim-review"  alert type "THRESHOLD", operator none, filters "TASK_TYPE IS claim-review"`,
			nearMissFooterNoInPlace, false},
		{"alertType absent", alertAbsent,
			`  rule-n  "Quality guardrail: claim-review"  alert type none, operator "LESS_THAN", filters "TASK_TYPE IS claim-review"`,
			nearMissFooterNoInPlace, false},
		{"TASK_TYPE IN one value", anomalyRule("rule-n", "claim-review", map[string]interface{}{
			"filters": taskTypeIn([]interface{}{"claim-review"}),
		}), `  rule-n  "Quality guardrail: claim-review"  alert type "THRESHOLD", operator "LESS_THAN", filters "TASK_TYPE IN claim-review"`,
			nearMissFooterInPlace("rule-n"), true},
		// The update would replace both filters with one TASK_TYPE IS filter,
		// widening a gpt-4o floor to every model of the type.
		{"TASK_TYPE IN one value plus MODEL", modelScoped,
			`  rule-n  "Quality guardrail: claim-review"  alert type "THRESHOLD", operator "LESS_THAN", filters "TASK_TYPE IN claim-review; MODEL IN gpt-4o"`,
			nearMissFooterNoInPlace, false},
	}
	for _, tc := range shapes {
		t.Run(tc.name, func(t *testing.T) {
			store := newGuardrailStore(tc.rule)
			srv := newStubServer(t, store.handler(t))

			_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")

			require.Error(t, err)
			reqs := store.all()
			require.Len(t, reqs, 1, "only the list GET")
			assert.Equal(t, http.MethodGet, reqs[0].method)
			assert.Equal(t, anomalyCollectionPath, reqs[0].escapedPath)

			msg := err.Error()
			assert.Equal(t, oneHeader+"\n"+tc.line+"\n"+tc.footer, msg)
			assert.Contains(t, msg, "revenium anomalies delete <id>")
			assert.Contains(t, msg, "--allow-other-quality-rules")
			if tc.inPlace {
				assert.Contains(t, msg, "revenium anomalies update <id> --filter TASK_TYPE:IS:<type>")
				assert.Contains(t, msg, "Only rule-n can be made the guardrail in place")
			} else {
				assert.NotContains(t, msg, inPlaceUpdateCommand)
			}
			assert.Contains(t, msg, "--period ONE_HOUR --threshold <percent>")
			assert.Len(t, store.snapshot(), 1, "the near-miss is untouched")
		})
	}

	t.Run("without --min-quality", func(t *testing.T) {
		store := newGuardrailStore(nearMissRule("rule-n", "claim-review", nil))
		srv := newStubServer(t, store.handler(t))

		_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-samples", "30")

		require.Error(t, err)
		assert.True(t, strings.HasPrefix(err.Error(), oneHeader+"\n"), err.Error())
		assert.NotContains(t, err.Error(), "--min-quality is required")
		assert.Equal(t, 0, store.writes())
		assert.Len(t, store.all(), 1)
	})

	t.Run("twice", func(t *testing.T) {
		store := newGuardrailStore(nearMissRule("rule-n", "claim-review", nil))
		srv := newStubServer(t, store.handler(t))

		_, first := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
		_, second := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")

		require.Error(t, first)
		require.Error(t, second)
		assert.Equal(t, first.Error(), second.Error(), "a repeated run gives the same refusal")
		assert.Equal(t, 0, store.writes(), "neither run writes")
		assert.Equal(t, 2, store.count(http.MethodGet), "one list GET per run")
		assert.Len(t, store.snapshot(), 1)
	})

	t.Run("two near-misses, server order b then a", func(t *testing.T) {
		store := newGuardrailStore(
			nearMissRule("rule-b", "claim-review", map[string]interface{}{"name": "B"}),
			nearMissRule("rule-a", "claim-review", map[string]interface{}{"name": "A"}),
		)
		srv := newStubServer(t, store.handler(t))

		_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")

		require.Error(t, err)
		msg := err.Error()
		assert.True(t, strings.HasPrefix(msg,
			`job type "claim-review" has no quality guardrail, but 2 other QUALITY_RATE floor rules are scoped to it alone; refusing to add a guardrail beside them:`+"\n"), msg)
		a, b := lineOf(msg, `  rule-a  "A"`), lineOf(msg, `  rule-b  "B"`)
		require.NotEqual(t, -1, a, msg)
		require.NotEqual(t, -1, b, msg)
		assert.Less(t, a, b, "rule-a is listed before rule-b, though the server returned rule-b first")
		assert.True(t, strings.HasSuffix(msg, "\n"+nearMissFooterNoInPlace), msg)
		assert.Equal(t, 0, store.writes())
	})

	mixed := func() *guardrailStore {
		return newGuardrailStore(
			nearMissRule("rule-f", "claim-review", nil),
			anomalyRule("rule-g", "claim-review", map[string]interface{}{"operatorType": "GREATER_THAN"}),
		)
	}

	t.Run("floor and GREATER_THAN: refusal names only the floor", func(t *testing.T) {
		store := mixed()
		srv := newStubServer(t, store.handler(t))

		_, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")

		require.Error(t, err)
		msg := err.Error()
		assert.True(t, strings.HasPrefix(msg, oneHeader+"\n"), msg)
		assert.Contains(t, msg, "  rule-f  ")
		assert.NotContains(t, msg, "rule-g")
		assert.Equal(t, 0, store.writes())
		assert.Len(t, store.all(), 1, "only the list GET")
	})

	t.Run("floor and GREATER_THAN with the override", func(t *testing.T) {
		store := mixed()
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review",
			"--min-quality", "0.9", "--allow-other-quality-rules")
		require.NoError(t, err, out)

		assert.Equal(t, 1, store.count(http.MethodPost))
		assert.Equal(t, 1, store.writes())
		assert.Contains(t, out, overrideOneFloorLine)
		f, g := lineOf(out, "note: rule rule-f ("), lineOf(out, "note: rule rule-g (")
		require.NotEqual(t, -1, f, out)
		require.NotEqual(t, -1, g, out)
		assert.Less(t, f, g, "the notes follow id order")
	})
}

// TestGuardrailSetRefusalNamesOnlyConvertibleRules pins the per-rule in-place
// offer: with several near-miss floors, the in-place sentence names only the
// rules `anomalies update` converts without widening, in listing order, each id
// rendered for the terminal, and the refusal writes nothing.
func TestGuardrailSetRefusalNamesOnlyConvertibleRules(t *testing.T) {
	const jobType = "claim-review"
	inForm := func(id string) map[string]interface{} {
		return anomalyRule(id, jobType, map[string]interface{}{
			"filters": taskTypeIn([]interface{}{jobType}),
		})
	}

	refusal := func(t *testing.T, rules ...map[string]interface{}) string {
		t.Helper()
		store := newGuardrailStore(rules...)
		srv := newStubServer(t, store.handler(t))

		_, err := runGuardrailSet(t, srv.URL, jobType, "--min-quality", "0.9")

		require.Error(t, err)
		reqs := store.all()
		require.Len(t, reqs, 1, "only the list GET")
		assert.Equal(t, http.MethodGet, reqs[0].method)
		assert.Equal(t, 0, store.writes(), "the refusal writes nothing")
		return err.Error()
	}

	t.Run("one convertible, one not", func(t *testing.T) {
		msg := refusal(t, nearMissRule("rule-b", jobType, nil), inForm("rule-a"))

		assert.Contains(t, msg, "\n  rule-a  ")
		assert.Contains(t, msg, "\n  rule-b  ")
		assert.True(t, strings.HasSuffix(msg, "\n"+nearMissFooterInPlace("rule-a")), msg)
		assert.NotContains(t, msg, "rule-b can be made")
	})

	t.Run("two convertible", func(t *testing.T) {
		msg := refusal(t, inForm("rule-c"), inForm("rule-a"))

		assert.True(t, strings.HasSuffix(msg, "\n"+nearMissFooterInPlace("rule-a", "rule-c")), msg)
		assert.Contains(t, msg, "Only rule-a and rule-c can be made the guardrail in place")
	})

	t.Run("three convertible", func(t *testing.T) {
		msg := refusal(t, inForm("rule-e"), inForm("rule-a"), inForm("rule-c"))

		assert.True(t, strings.HasSuffix(msg, "\n"+nearMissFooterInPlace("rule-a", "rule-c", "rule-e")), msg)
		assert.Contains(t, msg, "Only rule-a, rule-c and rule-e can be made the guardrail in place")
	})

	t.Run("hostile id", func(t *testing.T) {
		const hostile = "rule\x1b[31m-x"
		msg := refusal(t, inForm(hostile))

		safe := terminalSafeID(hostile)
		require.NotEqual(t, hostile, safe, "the hostile id must be rendered quoted")
		assert.Contains(t, msg, "Only "+safe+" can be made the guardrail in place")
		assert.True(t, strings.HasSuffix(msg, "\n"+nearMissFooterInPlace(safe)), msg)
		assert.NotContains(t, msg, "\x1b", "no raw escape byte reaches the message")
	})
}

// TestGuardrailSetUpdatesBesideNearMiss pins the adjacency edge: with the
// guardrail and a near-miss on one type, `set` updates the guardrail only and
// names the near-miss in one stderr note.
func TestGuardrailSetUpdatesBesideNearMiss(t *testing.T) {
	nearMiss := nearMissRule("rule-n", "claim-review", nil)
	store := newGuardrailStore(anomalyRule("rule-g", "claim-review", nil), nearMiss)
	srv := newStubServer(t, store.handler(t))

	out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
	require.NoError(t, err, out)

	assert.Equal(t, 0, store.count(http.MethodPost), "never a create")
	var puts []string
	for _, r := range store.all() {
		if r.method == http.MethodPut {
			puts = append(puts, r.escapedPath)
		}
	}
	assert.Equal(t, []string{anomalyCollectionPath + "/rule-g"}, puts, "one PUT, on the guardrail")

	rules := store.snapshot()
	require.Len(t, rules, 2)
	for _, r := range rules {
		if r["id"] == "rule-n" {
			assert.Equal(t, jsonRoundTrip(nearMiss), r, "the near-miss is unchanged")
		}
	}

	var notes []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "note: rule ") {
			notes = append(notes, line)
		}
	}
	require.Len(t, notes, 1, out)
	assert.True(t, strings.HasPrefix(notes[0], `note: rule rule-n ("`), notes[0])
}

// linesWithPrefix returns every line of out that starts with prefix.
func linesWithPrefix(out, prefix string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

// storedRuleByID returns the stored rule with id, or nil.
func storedRuleByID(store *guardrailStore, id string) map[string]interface{} {
	for _, r := range store.snapshot() {
		if r["id"] == id {
			return r
		}
	}
	return nil
}

// overrideOneFloorLine is the stderr line after a create beside one floor
// rule under --allow-other-quality-rules.
const overrideOneFloorLine = "note: --allow-other-quality-rules: created the guardrail beside 1 other QUALITY_RATE floor rule scoped to job type claim-review alone; both can alert on the same low quality."

// TestGuardrailSetCreatesBesideNonFloorRule pins JOBS-23's SC1: beside a
// QUALITY_RATE rule scoped to the type alone that is not a floor, `set`
// creates the guardrail with exactly one write, a POST, names the other rule
// in one stderr note, and leaves it byte-for-byte unchanged.
func TestGuardrailSetCreatesBesideNonFloorRule(t *testing.T) {
	shapes := []struct {
		name      string
		overrides map[string]interface{}
	}{
		{"GREATER_THAN", map[string]interface{}{"operatorType": "GREATER_THAN"}},
		{"RELATIVE_CHANGE", map[string]interface{}{"alertType": "RELATIVE_CHANGE"}},
		{"CUMULATIVE_USAGE", map[string]interface{}{"alertType": "CUMULATIVE_USAGE"}},
		{"DECREASES_BY", map[string]interface{}{"operatorType": "DECREASES_BY"}},
	}
	for _, tc := range shapes {
		t.Run(tc.name, func(t *testing.T) {
			nearMiss := anomalyRule("rule-n", "claim-review", tc.overrides)
			store := newGuardrailStore(nearMiss)
			srv := newStubServer(t, store.handler(t))

			out, err := runGuardrailSet(t, srv.URL, "claim-review", "--min-quality", "0.9")
			require.NoError(t, err, out)

			assert.Equal(t, 1, store.writes(), "exactly one write")
			assert.Equal(t, 1, store.count(http.MethodPost), "the write is a POST")
			assert.Len(t, linesWithPrefix(out, "note: rule rule-n ("), 1, out)
			assert.Empty(t, linesWithPrefix(out, "note: --allow-other-quality-rules"), out)
			assert.Equal(t, jsonRoundTrip(nearMiss), storedRuleByID(store, "rule-n"), "the other rule is unchanged")
			assert.True(t, isGuardrailFor(store.lastBody(http.MethodPost), "claim-review"),
				"the POST body is the guardrail")
		})
	}

	t.Run("hostile name", func(t *testing.T) {
		store := newGuardrailStore(anomalyRule("rule-\x1b[2Jz", "claim-review", map[string]interface{}{
			"operatorType": "GREATER_THAN",
			"name":         "evil\n  rule-x  forged",
		}))
		srv := newStubServer(t, store.handler(t))

		// stdout carries the styled table, whose own color codes are ESC
		// sequences, so stderr is captured on its own.
		resetGuardrailSetFlags(t)
		var stdout, stderr bytes.Buffer
		cmd.APIClient = stubClient(srv.URL, "team-33")
		cmd.Output = output.NewWithWriter(&stdout, &stdout, false, false)
		err := execJobs(&stderr, "types", "guardrail", "set", "claim-review", "--min-quality", "0.9")
		require.NoError(t, err, stderr.String())

		assert.Equal(t, 1, store.count(http.MethodPost))
		assert.NotContains(t, stderr.String(), "\x1b", "no raw ESC byte reaches the terminal")
		assert.Empty(t, linesWithPrefix(stderr.String(), "  rule-x"), "no forged line")
		assert.Empty(t, linesWithPrefix(stdout.String(), "  rule-x"), "no forged line")
		assert.Len(t, linesWithPrefix(stderr.String(), "note: rule "), 1, stderr.String())
		assert.Len(t, linesContaining(stderr.String(), `"rule-\x1b[2Jz"`), 1, stderr.String())
	})
}

// TestGuardrailSetOverride pins JOBS-23's SC2 override: with
// --allow-other-quality-rules, `set` creates beside a floor rule with exactly
// one write and says so on stderr, and the override never reaches the refusal
// beside two or more matching guardrails nor changes the update path.
func TestGuardrailSetOverride(t *testing.T) {
	t.Run("floor near-miss creates with one POST", func(t *testing.T) {
		nearMiss := nearMissRule("rule-n", "claim-review", nil)
		store := newGuardrailStore(nearMiss)
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review",
			"--min-quality", "0.9", "--allow-other-quality-rules")
		require.NoError(t, err, out)

		assert.Equal(t, 1, store.writes(), "exactly one write")
		assert.Equal(t, 1, store.count(http.MethodPost), "the write is a POST")
		assert.Equal(t, []string{overrideOneFloorLine},
			linesWithPrefix(out, "note: --allow-other-quality-rules"), out)
		assert.Len(t, linesWithPrefix(out, "note: rule rule-n ("), 1, out)
		assert.Equal(t, jsonRoundTrip(nearMiss), storedRuleByID(store, "rule-n"), "the near-miss is unchanged")
	})

	t.Run("two guardrails still refused", func(t *testing.T) {
		store := newGuardrailStore(
			anomalyRule("rule-1", "claim-review", nil),
			anomalyRule("rule-2", "claim-review", nil),
		)
		srv := newStubServer(t, store.handler(t))

		_, err := runGuardrailSet(t, srv.URL, "claim-review",
			"--min-quality", "0.9", "--allow-other-quality-rules")

		require.Error(t, err)
		assert.Contains(t, err.Error(), `found 2 quality guardrails for job type "claim-review"`)
		assert.Equal(t, 0, store.writes(), "the override never writes past the never-guess refusal")
		assert.Len(t, store.all(), 1, "only the list GET")
	})

	t.Run("guardrail plus floor near-miss updates in place", func(t *testing.T) {
		nearMiss := nearMissRule("rule-n", "claim-review", nil)
		store := newGuardrailStore(anomalyRule("rule-g", "claim-review", nil), nearMiss)
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review",
			"--min-quality", "0.9", "--allow-other-quality-rules")
		require.NoError(t, err, out)

		assert.Equal(t, 0, store.count(http.MethodPost), "never a create")
		var puts []string
		for _, r := range store.all() {
			if r.method == http.MethodPut {
				puts = append(puts, r.escapedPath)
			}
		}
		assert.Equal(t, []string{anomalyCollectionPath + "/rule-g"}, puts, "one PUT, on the guardrail")
		assert.Equal(t, jsonRoundTrip(nearMiss), storedRuleByID(store, "rule-n"), "the near-miss is unchanged")
		assert.Len(t, linesWithPrefix(out, "note: rule rule-n ("), 1, out)
		assert.Empty(t, linesWithPrefix(out, "note: --allow-other-quality-rules"), out)
	})

	t.Run("no near-miss creates as before", func(t *testing.T) {
		store := newGuardrailStore()
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review",
			"--min-quality", "0.9", "--allow-other-quality-rules")
		require.NoError(t, err, out)

		assert.Equal(t, 1, store.count(http.MethodPost))
		assert.Equal(t, 1, store.writes())
		assert.Empty(t, linesWithPrefix(out, "note: rule "), out)
		assert.Empty(t, linesWithPrefix(out, "note: --allow-other-quality-rules"), out)
	})

	t.Run("two floor near-misses, server order b then a", func(t *testing.T) {
		store := newGuardrailStore(
			nearMissRule("rule-b", "claim-review", map[string]interface{}{"name": "B"}),
			nearMissRule("rule-a", "claim-review", map[string]interface{}{"name": "A"}),
		)
		srv := newStubServer(t, store.handler(t))

		out, err := runGuardrailSet(t, srv.URL, "claim-review",
			"--min-quality", "0.9", "--allow-other-quality-rules")
		require.NoError(t, err, out)

		assert.Equal(t, 1, store.count(http.MethodPost))
		assert.Equal(t, 1, store.writes())
		assert.Contains(t, out,
			"note: --allow-other-quality-rules: created the guardrail beside 2 other QUALITY_RATE floor rules")
		a, b := lineOf(out, "note: rule rule-a ("), lineOf(out, "note: rule rule-b (")
		require.NotEqual(t, -1, a, out)
		require.NotEqual(t, -1, b, out)
		assert.Less(t, a, b, "rule-a is noted before rule-b, though the server returned rule-b first")
	})

	t.Run("without --min-quality", func(t *testing.T) {
		store := newGuardrailStore(nearMissRule("rule-n", "claim-review", nil))
		srv := newStubServer(t, store.handler(t))

		_, err := runGuardrailSet(t, srv.URL, "claim-review",
			"--allow-other-quality-rules", "--min-samples", "30")

		require.Error(t, err)
		assert.Contains(t, err.Error(), "--min-quality is required")
		assert.Equal(t, 0, store.writes())
	})
}

// TestGuardrailSetHelpNamesOverride pins `guardrail set --help`: the Long text
// describes the floor-only refusal and the override, the flag is registered as
// a false-by-default bool whose usage keeps the two-or-more refusal, and an
// Example shows it.
func TestGuardrailSetHelpNamesOverride(t *testing.T) {
	c, _, err := Cmd.Find([]string{"types", "guardrail", "set"})
	require.NoError(t, err)

	long := strings.Join(strings.Fields(c.Long), " ")
	assert.Contains(t, long, "pass --allow-other-quality-rules to create the guardrail anyway")
	assert.Contains(t, long, "The override never chooses between two or more guardrails.")

	fl := c.Flags().Lookup("allow-other-quality-rules")
	require.NotNil(t, fl)
	assert.Equal(t, "false", fl.DefValue)
	assert.Contains(t, fl.Usage, "two or more guardrails")

	assert.Contains(t, c.Example, "--allow-other-quality-rules")
}
