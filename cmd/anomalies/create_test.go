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

func TestCreateAnomaly(t *testing.T) {
	var receivedBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/v2/api/sources/ai/anomaly", r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &receivedBody)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-new", "label": "My Rule", "status": "active"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"--name", "My Rule", "--threshold", "100"})
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "anom-new")
	assert.Equal(t, "My Rule", receivedBody["name"])
	assert.Equal(t, "THRESHOLD", receivedBody["alertType"])
	assert.Equal(t, "DAILY", receivedBody["periodDuration"])
	assert.Equal(t, true, receivedBody["enabled"])
	assert.Equal(t, false, receivedBody["firing"])
}

func TestCreateAnomalyMinimal(t *testing.T) {
	var receivedBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &receivedBody)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-new", "label": "My Rule", "status": "active"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"--name", "My Rule", "--threshold", "100"})
	err := c.Execute()

	require.NoError(t, err)
	assert.Equal(t, "My Rule", receivedBody["name"])
	assert.Equal(t, "THRESHOLD", receivedBody["alertType"])
	assert.Equal(t, "TOTAL_COST", receivedBody["metricType"])
	assert.Equal(t, "GREATER_THAN", receivedBody["operatorType"])
}

func TestCreateAnomalyFilters(t *testing.T) {
	var rawBody []byte
	var receivedBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ = io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(rawBody, &receivedBody))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-new", "label": "Scoped"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{
		"--name", "Scoped", "--threshold", "100",
		"--filter", "TASK_TYPE:IS:claim-review",
		"--filter", "MODEL:IN:gpt-4o,gpt-4.1",
		"--min-sample-count", "30",
	})
	require.NoError(t, c.Execute())

	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
		map[string]interface{}{"dimension": "MODEL", "operator": "IN", "values": []interface{}{"gpt-4o", "gpt-4.1"}},
	}, receivedBody["filters"])
	assert.Equal(t, float64(30), receivedBody["minSampleCount"])
	assert.Contains(t, string(rawBody), `"minSampleCount":30`)

	filters, ok := receivedBody["filters"].([]interface{})
	require.True(t, ok)
	require.Len(t, filters, 2)
	assert.NotContains(t, filters[0].(map[string]interface{}), "values")
	assert.NotContains(t, filters[1].(map[string]interface{}), "value")
	assert.Equal(t, false, receivedBody["firing"])
}

// requestCounter counts requests reaching a stub server. The handler runs on
// the server's goroutine, so the counter is mutex-guarded (copied from
// cmd/jobs/stub_test.go, where it is unexported).
type requestCounter struct {
	mu sync.Mutex
	n  int
}

func (c *requestCounter) inc() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
}

func (c *requestCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// setDryRun turns on the root persistent --dry-run flag for the duration of
// the test and restores it afterwards. The command under test has no parent
// here, so --dry-run cannot be passed as an argument; setting the pflag value
// writes through to the variable cmd.DryRun() reads.
func setDryRun(t *testing.T) {
	t.Helper()
	fl := cmd.Root().PersistentFlags().Lookup("dry-run")
	require.NotNil(t, fl, "root persistent flag --dry-run must exist")

	prevValue := fl.Value.String()
	prevChanged := fl.Changed
	require.NoError(t, fl.Value.Set("true"))
	fl.Changed = true

	t.Cleanup(func() {
		_ = fl.Value.Set(prevValue)
		fl.Changed = prevChanged
	})
}

// countingStub starts a server that counts requests, records the last body,
// and answers every request with a minimal anomaly.
func countingStub(t *testing.T) (*requestCounter, *map[string]interface{}) {
	t.Helper()
	counter := &requestCounter{}
	received := map[string]interface{}{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counter.inc()
		body, _ := io.ReadAll(r.Body)
		received = map[string]interface{}{}
		_ = json.Unmarshal(body, &received)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-new", "label": "Rule"}`)
	}))
	t.Cleanup(srv.Close)
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	return counter, &received
}

func TestCreateAnomalyCommaValueStaysOneFilter(t *testing.T) {
	counter, received := countingStub(t)
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"--name", "R", "--threshold", "1", "--filter", "AGENT:IS:x,y"})
	require.NoError(t, c.Execute())

	assert.Equal(t, 1, counter.count())
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "AGENT", "operator": "IS", "value": "x,y"},
	}, (*received)["filters"])
}

func TestCreateAnomalyDryRunShowsScope(t *testing.T) {
	counter, _ := countingStub(t)
	setDryRun(t)
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, true, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{
		"--name", "R", "--threshold", "1",
		"--filter", "TASK_TYPE:IS:claim-review",
		"--min-sample-count", "30",
	})
	err := c.Execute()

	assert.Equal(t, 0, counter.count())
	require.NoError(t, err)

	var rendered map[string]interface{}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rendered))
	assert.Equal(t, true, rendered["dry_run"])
	body, ok := rendered["body"].(map[string]interface{})
	require.True(t, ok, "dry-run output must carry the body")
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
	}, body["filters"])
	assert.Equal(t, float64(30), body["minSampleCount"])
}

func TestCreateAnomalyRefusesBadFilterBeforeRequest(t *testing.T) {
	for name, args := range map[string][]string{
		"dev-only dimension":   {"--filter", "ORG_UNIT:IS:x"},
		"empty value":          {"--filter", "TASK_TYPE:IS:"},
		"min-sample-count 0":   {"--min-sample-count", "0"},
		"min-sample-count max": {"--min-sample-count", "2147483648"},
	} {
		t.Run(name, func(t *testing.T) {
			counter, _ := countingStub(t)
			var buf bytes.Buffer
			cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

			c := newCreateCmd()
			c.SetOut(&buf)
			c.SetErr(&buf)
			c.SetArgs(append([]string{"--name", "R", "--threshold", "1"}, args...))
			err := c.Execute()

			assert.Equal(t, 0, counter.count())
			require.Error(t, err)
		})
	}
}

func TestCreateAnomalyNoScopeFlagsOmitsKeys(t *testing.T) {
	counter, received := countingStub(t)
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"--name", "R", "--threshold", "1"})
	require.NoError(t, c.Execute())

	assert.Equal(t, 1, counter.count())
	assert.NotContains(t, *received, "filters")
	assert.NotContains(t, *received, "minSampleCount")
}

func TestCreateAnomalyOneRequestPerRun(t *testing.T) {
	counter, _ := countingStub(t)
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	for i := 1; i <= 2; i++ {
		c := newCreateCmd()
		c.SetOut(&buf)
		c.SetArgs([]string{"--name", "R", "--threshold", "1", "--filter", "TASK_TYPE:IS:x"})
		require.NoError(t, c.Execute())
		assert.Equal(t, i, counter.count(), "each run issues exactly one POST and no duplicate detection")
	}
}

// runAnomalyCreate executes anomalies create with a separate stderr buffer and
// a separate formatter buffer, so a warning on stderr can be told apart from
// the rendered result.
func runAnomalyCreate(t *testing.T, jsonMode bool, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	cmd.Output = output.NewWithWriter(&outBuf, &outBuf, jsonMode, false)
	c := newCreateCmd()
	c.SetOut(&outBuf)
	c.SetErr(&errBuf)
	c.SetArgs(append([]string{"--name", "R", "--threshold", "95"}, args...))
	err = c.Execute()
	return outBuf.String(), errBuf.String(), err
}

func TestCreateAnomalyQualityRateWarn(t *testing.T) {
	counter, received := countingStub(t)

	stdout, stderr, err := runAnomalyCreate(t, false, "--metric-type", "QUALITY_RATE")

	require.NoError(t, err)
	assert.Contains(t, stderr, "covers every job type")
	assert.Contains(t, stderr, "revenium jobs types guardrail set")
	assert.Equal(t, 1, strings.Count(stderr, "warning:"))
	assert.NotContains(t, stdout, "covers every job type")
	assert.Equal(t, 1, counter.count(), "the warning never refuses: the POST is still sent")
	assert.Equal(t, "QUALITY_RATE", (*received)["metricType"])
}

func TestCreateAnomalyQualityRateWarnCaseInsensitive(t *testing.T) {
	countingStub(t)
	_, stderr, err := runAnomalyCreate(t, false, "--metric-type", "quality_rate")
	require.NoError(t, err)
	assert.Contains(t, stderr, "covers every job type")
}

func TestCreateAnomalyQualityRateNoWarn(t *testing.T) {
	for name, args := range map[string][]string{
		"TASK_TYPE IS filter":         {"--metric-type", "QUALITY_RATE", "--filter", "TASK_TYPE:IS:x"},
		"TASK_TYPE IN filter":         {"--metric-type", "QUALITY_RATE", "--filter", "TASK_TYPE:IN:a,b"},
		"TASK_TYPE after other scope": {"--metric-type", "QUALITY_RATE", "--filter", "MODEL:IS:m", "--filter", "TASK_TYPE:IS:x"},
		"TOTAL_COST metric":           {"--metric-type", "TOTAL_COST"},
		"default metric":              {},
	} {
		t.Run(name, func(t *testing.T) {
			counter, _ := countingStub(t)
			_, stderr, err := runAnomalyCreate(t, false, args...)
			require.NoError(t, err)
			assert.NotContains(t, stderr, "covers every job type")
			assert.Equal(t, 1, counter.count())
		})
	}
}

func TestCreateAnomalyQualityRateWarnOtherScopeOnly(t *testing.T) {
	countingStub(t)
	_, stderr, err := runAnomalyCreate(t, false, "--metric-type", "QUALITY_RATE", "--filter", "MODEL:IS:gpt-4o")
	require.NoError(t, err)
	assert.Contains(t, stderr, "covers every job type", "a non-TASK_TYPE filter still covers every job type")
}

func TestCreateAnomalyQualityRateWarnDryRun(t *testing.T) {
	counter, _ := countingStub(t)
	setDryRun(t)

	// One shared buffer for stderr and the formatter, so the order of the
	// warning and the preview is observable.
	var shared bytes.Buffer
	cmd.Output = output.NewWithWriter(&shared, &shared, false, false)
	c := newCreateCmd()
	c.SetOut(&shared)
	c.SetErr(&shared)
	c.SetArgs([]string{"--name", "R", "--threshold", "95", "--metric-type", "QUALITY_RATE"})
	err := c.Execute()

	assert.Equal(t, 0, counter.count())
	require.NoError(t, err)
	out := shared.String()
	warnAt := strings.Index(out, "covers every job type")
	previewAt := strings.Index(out, "Dry run:")
	require.GreaterOrEqual(t, warnAt, 0, "warning must print under --dry-run")
	require.GreaterOrEqual(t, previewAt, 0, "preview must print")
	assert.Less(t, warnAt, previewAt, "warning prints before the preview")
}

// noteLines counts the stderr lines that are the QUALITY_RATE percent note.
func noteLines(stderr string) int {
	n := 0
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "note: a QUALITY_RATE --threshold is read as a percent") {
			n++
		}
	}
	return n
}

func TestCreateAnomalyQualityRateThresholdNote(t *testing.T) {
	t.Run("unscoped", func(t *testing.T) {
		counter, received := countingStub(t)
		_, stderr, err := runAnomalyCreate(t, false, "--metric-type", "QUALITY_RATE", "--threshold", "0.95")
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(stderr, "warning:"))
		assert.Equal(t, 1, noteLines(stderr))
		assert.Equal(t, 0.95, (*received)["threshold"], "the note never changes the threshold on the wire")
		assert.Equal(t, 1, counter.count())
	})

	t.Run("scoped", func(t *testing.T) {
		counter, received := countingStub(t)
		_, stderr, err := runAnomalyCreate(t, false,
			"--metric-type", "QUALITY_RATE", "--threshold", "0.95", "--filter", "TASK_TYPE:IS:x")
		require.NoError(t, err)
		assert.NotContains(t, stderr, "warning:")
		assert.Equal(t, 1, noteLines(stderr))
		assert.Equal(t, 0.95, (*received)["threshold"])
		assert.Equal(t, 1, counter.count())
	})

	t.Run("percent typed", func(t *testing.T) {
		counter, _ := countingStub(t)
		_, stderr, err := runAnomalyCreate(t, false,
			"--metric-type", "QUALITY_RATE", "--threshold", "95", "--filter", "TASK_TYPE:IS:x")
		require.NoError(t, err)
		assert.Equal(t, 0, noteLines(stderr))
		assert.NotContains(t, stderr, "note:")
		assert.Equal(t, 1, counter.count())
	})

	t.Run("dry run, json", func(t *testing.T) {
		counter, _ := countingStub(t)
		setDryRun(t)
		stdout, stderr, err := runAnomalyCreate(t, true, "--metric-type", "QUALITY_RATE", "--threshold", "0.95")
		require.NoError(t, err)
		assert.Equal(t, 0, counter.count())
		assert.Equal(t, 1, noteLines(stderr))
		var rendered map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &rendered), "stdout is one JSON document")
		assert.Equal(t, true, rendered["dry_run"])
	})

	t.Run("other metric", func(t *testing.T) {
		counter, _ := countingStub(t)
		_, stderr, err := runAnomalyCreate(t, false, "--metric-type", "TOTAL_COST", "--threshold", "0.5")
		require.NoError(t, err)
		assert.Equal(t, 0, noteLines(stderr))
		assert.Equal(t, 1, counter.count())
	})
}

func TestCreateAnomalyThresholdHelpStatesPercent(t *testing.T) {
	fl := newCreateCmd().Flags().Lookup("threshold")
	require.NotNil(t, fl)
	assert.Contains(t, fl.Usage, "a QUALITY_RATE threshold is a percent (95 = 95%)")
}
