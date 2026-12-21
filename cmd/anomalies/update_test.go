package anomalies

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateAnomaly(t *testing.T) {
	var receivedBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources/ai/anomaly/anom-1", r.URL.Path)
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"id":   "anom-1",
				"name": "Old Rule",
			})
			return
		}
		assert.Equal(t, "PUT", r.Method)
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &receivedBody)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-1", "label": "Updated Rule", "status": "active"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newUpdateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"anom-1", "--name", "Updated Rule"})
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "Updated Rule")
	assert.Equal(t, "Updated Rule", receivedBody["name"])
}

func TestUpdateAnomalyNoFields(t *testing.T) {
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newUpdateCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs([]string{"anom-1"})
	err := c.Execute()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no fields specified to update")
}

// readShapedRule is a GET fixture in the AIAnomalyResource_Read shape, scoped
// to one job type with a 30-sample floor and a nested team.
const readShapedRule = `{
  "id": "anom-1",
  "name": "Claim review quality",
  "label": "Claim review quality",
  "metricType": "QUALITY_RATE",
  "alertType": "THRESHOLD",
  "operatorType": "LESS_THAN",
  "threshold": 0.9,
  "periodDuration": "DAILY",
  "enabled": true,
  "firing": false,
  "filters": [{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"}],
  "minSampleCount": 30,
  "team": {"id": "team-x", "label": "Team X"},
  "created": "2026-10-01T10:00:00Z",
  "_links": {"self": {"href": "https://api.example/v2/api/sources/ai/anomaly/anom-1"}}
}`

// updateStub serves getDoc on GET and records every PUT body verbatim. It
// counts every request and records each request's method and escaped path.
type updateStub struct {
	counter   *requestCounter
	mu        sync.Mutex
	methods   []string
	paths     []string
	putBodies [][]byte
}

func (s *updateStub) puts() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.putBodies...)
}

func (s *updateStub) lastPut(t *testing.T) map[string]interface{} {
	t.Helper()
	all := s.puts()
	require.NotEmpty(t, all, "expected a PUT")
	var m map[string]interface{}
	require.NoError(t, json.Unmarshal(all[len(all)-1], &m))
	return m
}

func newUpdateStub(t *testing.T, getDoc, teamID string) *updateStub {
	t.Helper()
	s := &updateStub{counter: &requestCounter{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.counter.inc()
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.methods = append(s.methods, r.Method)
		s.paths = append(s.paths, r.URL.EscapedPath())
		if r.Method == "PUT" {
			s.putBodies = append(s.putBodies, body)
		}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "PUT" {
			_, _ = w.Write(body)
			return
		}
		fmt.Fprint(w, getDoc)
	}))
	t.Cleanup(srv.Close)
	cmd.APIClient = api.NewClient(srv.URL, "test-key", teamID, "", "", false)
	return s
}

// runAnomalyUpdate executes anomalies update with separate stdout and stderr.
func runAnomalyUpdate(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	cmd.Output = output.NewWithWriter(&outBuf, &outBuf, false, false)
	c := newUpdateCmd()
	c.SetOut(&outBuf)
	c.SetErr(&errBuf)
	c.SetArgs(args)
	err = c.Execute()
	return outBuf.String(), errBuf.String(), err
}

var claimReviewFilter = []interface{}{
	map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
}

func TestUpdateAnomalyPreservesScope(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	_, _, err := runAnomalyUpdate(t, "anom-1", "--name", "New")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	assert.Equal(t, []string{"GET", "PUT"}, s.methods)

	put := s.lastPut(t)
	assert.Equal(t, "New", put["name"])
	assert.Equal(t, claimReviewFilter, put["filters"])
	assert.Equal(t, float64(30), put["minSampleCount"])
	assert.Equal(t, "team-x", put["teamId"])
}

func TestUpdateAnomalyFilterReplaces(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	_, _, err := runAnomalyUpdate(t, "anom-1", "--filter", "MODEL:IS:gpt-4o")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	put := s.lastPut(t)
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "MODEL", "operator": "IS", "value": "gpt-4o"},
	}, put["filters"])
	assert.Equal(t, float64(30), put["minSampleCount"])
}

func TestUpdateAnomalyClearFilters(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	_, _, err := runAnomalyUpdate(t, "anom-1", "--clear-filters")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	puts := s.puts()
	require.Len(t, puts, 1)
	assert.Contains(t, string(puts[0]), `"filters":[]`)
	put := s.lastPut(t)
	assert.Equal(t, float64(30), put["minSampleCount"])
}

func TestUpdateAnomalyMinSampleCount(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	_, _, err := runAnomalyUpdate(t, "anom-1", "--min-sample-count", "50")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	put := s.lastPut(t)
	assert.Equal(t, float64(50), put["minSampleCount"])
	assert.Equal(t, claimReviewFilter, put["filters"])
}

func TestUpdateAnomalyFilterAndClearExclusive(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	_, _, err := runAnomalyUpdate(t, "anom-1", "--filter", "MODEL:IS:gpt-4o", "--clear-filters")

	assert.Equal(t, 0, s.counter.count())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "clear-filters")
}

func TestUpdateAnomalyNullScopePreserved(t *testing.T) {
	s := newUpdateStub(t, `{"id": "anom-1", "name": "Old", "enabled": true, "firing": false, "filters": null, "minSampleCount": null}`, "")
	_, _, err := runAnomalyUpdate(t, "anom-1", "--name", "x")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	put := s.lastPut(t)
	v, ok := put["filters"]
	assert.True(t, ok, "filters key must be present")
	assert.Nil(t, v)
	v, ok = put["minSampleCount"]
	assert.True(t, ok, "minSampleCount key must be present")
	assert.Nil(t, v)
}

func TestUpdateAnomalyNoTeamInjection(t *testing.T) {
	s := newUpdateStub(t, `{"id": "anom-1", "name": "Old", "enabled": true, "firing": false}`, "team-cfg")
	_, _, err := runAnomalyUpdate(t, "anom-1", "--name", "x")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	put := s.lastPut(t)
	assert.NotContains(t, put, "teamId")
}

func TestUpdateAnomalyIdempotent(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	for i := 0; i < 2; i++ {
		_, _, err := runAnomalyUpdate(t, "anom-1", "--min-sample-count", "30")
		require.NoError(t, err)
	}

	assert.Equal(t, 4, s.counter.count())
	puts := s.puts()
	require.Len(t, puts, 2)
	assert.Equal(t, string(puts[0]), string(puts[1]))
}

func TestUpdateAnomalyDryRunNote(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	setDryRun(t)
	stdout, stderr, err := runAnomalyUpdate(t, "anom-1", "--min-sample-count", "30")

	assert.Equal(t, 0, s.counter.count())
	require.NoError(t, err)
	assert.Contains(t, stdout, "Dry run: update anomaly")
	assert.Contains(t, stderr, "fields not shown")
	assert.Contains(t, stderr, "kept")
}

// assertUnscopedWarning checks that stderr carries exactly one warning line
// announcing that the update left a QUALITY_RATE rule covering every job type.
func assertUnscopedWarning(t *testing.T, stderr string) {
	t.Helper()
	assert.Equal(t, 1, strings.Count(stderr, "warning:"), "exactly one warning line")
	assert.Contains(t, stderr, "covers every job type")
	assert.Contains(t, stderr, "does not find it")
	assert.NotContains(t, stderr, "no longer")
}

func TestUpdateAnomalyClearFiltersWarnsQualityRate(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	stdout, stderr, err := runAnomalyUpdate(t, "anom-1", "--clear-filters")

	assert.Equal(t, 2, s.counter.count(), "the warning costs no request")
	require.NoError(t, err)
	assert.Equal(t, []string{"GET", "PUT"}, s.methods)
	assertUnscopedWarning(t, stderr)
	assert.NotContains(t, stdout, "covers every job type")
}

func TestUpdateAnomalyFilterWithoutTaskTypeWarns(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	_, stderr, err := runAnomalyUpdate(t, "anom-1", "--filter", "MODEL:IS:gpt-4o")

	assert.Equal(t, 2, s.counter.count(), "the warning costs no request")
	require.NoError(t, err)
	assertUnscopedWarning(t, stderr)
}

func TestUpdateAnomalyKeepsTaskTypeNoWarn(t *testing.T) {
	for name, filter := range map[string]string{
		"TASK_TYPE IS": "TASK_TYPE:IS:other",
		"TASK_TYPE IN": "TASK_TYPE:IN:a,b",
	} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStub(t, readShapedRule, "")
			_, stderr, err := runAnomalyUpdate(t, "anom-1", "--filter", filter)

			assert.Equal(t, 2, s.counter.count())
			require.NoError(t, err)
			assert.NotContains(t, stderr, "warning:")
		})
	}
}

func TestUpdateAnomalyNameOnlyNoWarn(t *testing.T) {
	s := newUpdateStub(t, `{"id": "anom-1", "name": "Old", "metricType": "QUALITY_RATE", "enabled": true, "firing": false, "filters": null}`, "")
	_, stderr, err := runAnomalyUpdate(t, "anom-1", "--name", "x")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	assert.NotContains(t, stderr, "warning:", "a rename of an already tenant-wide rule is not warned again")
}

func TestUpdateAnomalyNonQualityRateNoWarn(t *testing.T) {
	s := newUpdateStub(t, `{"id": "anom-1", "name": "Spend", "metricType": "TOTAL_COST", "enabled": true, "firing": false, "filters": [{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"}]}`, "")
	_, stderr, err := runAnomalyUpdate(t, "anom-1", "--clear-filters")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	assert.NotContains(t, stderr, "warning:")
}

func TestUpdateAnomalyDryRunNotesUnscopedQualityRate(t *testing.T) {
	t.Run("--clear-filters notes the risk", func(t *testing.T) {
		s := newUpdateStub(t, readShapedRule, "")
		setDryRun(t)
		stdout, stderr, err := runAnomalyUpdate(t, "anom-1", "--clear-filters")

		assert.Equal(t, 0, s.counter.count(), "the dry-run note issues no request")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Dry run: update anomaly")
		assert.Contains(t, stderr, "fields not shown", "the merge note still prints")
		assert.Contains(t, stderr, "every job type")
		assert.Equal(t, 1, strings.Count(stderr, "every job type"), "one unscoped note")
		assert.NotContains(t, stderr, "warning:", "a dry run cannot read the metric, so it notes, not warns")
	})

	t.Run("--filter without TASK_TYPE notes the risk", func(t *testing.T) {
		s := newUpdateStub(t, readShapedRule, "")
		setDryRun(t)
		_, stderr, err := runAnomalyUpdate(t, "anom-1", "--filter", "MODEL:IS:gpt-4o")

		assert.Equal(t, 0, s.counter.count())
		require.NoError(t, err)
		assert.Contains(t, stderr, "every job type")
	})

	t.Run("--filter TASK_TYPE has no unscoped note", func(t *testing.T) {
		s := newUpdateStub(t, readShapedRule, "")
		setDryRun(t)
		_, stderr, err := runAnomalyUpdate(t, "anom-1", "--filter", "TASK_TYPE:IS:x")

		assert.Equal(t, 0, s.counter.count())
		require.NoError(t, err)
		assert.Contains(t, stderr, "fields not shown")
		assert.NotContains(t, stderr, "every job type")
	})

	t.Run("no scope flag has no unscoped note", func(t *testing.T) {
		s := newUpdateStub(t, readShapedRule, "")
		setDryRun(t)
		_, stderr, err := runAnomalyUpdate(t, "anom-1", "--name", "x")

		assert.Equal(t, 0, s.counter.count())
		require.NoError(t, err)
		assert.NotContains(t, stderr, "every job type")
	})
}

// TestUpdateAnomalyClearFiltersFalse pins that --clear-filters=false, which
// names the flag but leaves the filters alone, neither notes nor warns and
// keeps the stored filters on the PUT.
func TestUpdateAnomalyClearFiltersFalse(t *testing.T) {
	t.Run("tenant-wide rule, real run", func(t *testing.T) {
		s := newUpdateStub(t, `{"id": "anom-1", "name": "Old", "metricType": "QUALITY_RATE", "enabled": true, "firing": false, "filters": null}`, "")
		_, stderr, err := runAnomalyUpdate(t, "anom-1", "--name", "x", "--clear-filters=false")

		require.NoError(t, err)
		assert.Equal(t, []string{"GET", "PUT"}, s.methods)
		assert.NotContains(t, stderr, "warning:")
		put := s.lastPut(t)
		v, ok := put["filters"]
		assert.True(t, ok, "filters key must be present")
		assert.Nil(t, v, "a stored null stays null")
	})

	t.Run("scoped rule, real run", func(t *testing.T) {
		s := newUpdateStub(t, readShapedRule, "")
		_, stderr, err := runAnomalyUpdate(t, "anom-1", "--name", "x", "--clear-filters=false")

		require.NoError(t, err)
		assert.Equal(t, claimReviewFilter, s.lastPut(t)["filters"])
		assert.NotContains(t, stderr, "warning:")
	})

	t.Run("dry run", func(t *testing.T) {
		s := newUpdateStub(t, readShapedRule, "")
		setDryRun(t)
		_, stderr, err := runAnomalyUpdate(t, "anom-1", "--name", "x", "--clear-filters=false")

		require.NoError(t, err)
		assert.Equal(t, 0, s.counter.count())
		assert.Contains(t, stderr, "fields not shown")
		assert.NotContains(t, stderr, "every job type")
	})

	t.Run("alone", func(t *testing.T) {
		s := newUpdateStub(t, readShapedRule, "")
		_, _, err := runAnomalyUpdate(t, "anom-1", "--clear-filters=false")

		require.Error(t, err)
		assert.Contains(t, err.Error(), "no fields specified to update")
		assert.Equal(t, 0, s.counter.count())
	})
}

func TestUpdateAnomalyEscapesID(t *testing.T) {
	s := newUpdateStub(t, readShapedRule, "")
	_, _, err := runAnomalyUpdate(t, "anom/1", "--name", "x")

	assert.Equal(t, 2, s.counter.count())
	require.NoError(t, err)
	assert.Equal(t, []string{
		"/v2/api/sources/ai/anomaly/anom%2F1",
		"/v2/api/sources/ai/anomaly/anom%2F1",
	}, s.paths)
}
