package alerts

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

func TestCreateAlert(t *testing.T) {
	var receivedBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/v2/api/sources/ai/anomaly", r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &receivedBody)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-new", "label": "High Cost Alert", "created": "2026-01-15T10:00:00Z"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"--name", "High Cost Alert", "--threshold", "100"})
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "anom-new")
	assert.Equal(t, "High Cost Alert", receivedBody["name"])
	assert.Equal(t, "THRESHOLD", receivedBody["alertType"])
	assert.Equal(t, "DAILY", receivedBody["periodDuration"])
	assert.Equal(t, true, receivedBody["enabled"])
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

// countingStub starts a server that counts requests, keeps the raw bytes of
// the last body, and answers every request with a minimal anomaly.
func countingStub(t *testing.T) (*requestCounter, *[]byte) {
	t.Helper()
	counter := &requestCounter{}
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counter.inc()
		raw, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-new", "label": "Rule"}`)
	}))
	t.Cleanup(srv.Close)
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	return counter, &raw
}

func TestCreateAlertFilters(t *testing.T) {
	counter, raw := countingStub(t)
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{
		"--name", "A", "--threshold", "100",
		"--filter", "TASK_TYPE:IS:claim-review",
		"--filter", "MODEL:IN:gpt-4o,gpt-4.1",
		"--min-sample-count", "30",
	})
	require.NoError(t, c.Execute())
	require.Equal(t, 1, counter.count())

	var received map[string]interface{}
	require.NoError(t, json.Unmarshal(*raw, &received))
	// Identical to TestCreateAnomalyFilters in cmd/anomalies (D-33-12 parity).
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
		map[string]interface{}{"dimension": "MODEL", "operator": "IN", "values": []interface{}{"gpt-4o", "gpt-4.1"}},
	}, received["filters"])
	assert.Equal(t, float64(30), received["minSampleCount"])
	assert.Contains(t, string(*raw), `"minSampleCount":30`)
	assert.Equal(t, false, received["firing"])
}

func TestCreateAlertDryRunShowsScope(t *testing.T) {
	counter, _ := countingStub(t)
	setDryRun(t)
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, true, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{
		"--name", "A", "--threshold", "1",
		"--filter", "TASK_TYPE:IS:claim-review",
		"--min-sample-count", "30",
	})
	err := c.Execute()

	assert.Equal(t, 0, counter.count())
	require.NoError(t, err)

	var rendered map[string]interface{}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rendered))
	body, ok := rendered["body"].(map[string]interface{})
	require.True(t, ok, "dry-run output must carry the body")
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
	}, body["filters"])
	assert.Equal(t, float64(30), body["minSampleCount"])
}

func TestCreateAlertRefusesBadFilterBeforeRequest(t *testing.T) {
	counter, _ := countingStub(t)
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCreateCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs([]string{"--name", "A", "--threshold", "1", "--filter", "ORG_UNIT:IS:x"})
	err := c.Execute()

	assert.Equal(t, 0, counter.count())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DEPARTMENT")
}

// runAlertCreate executes alerts create with a separate stderr buffer and a
// separate formatter buffer, so a warning on stderr can be told apart from
// the rendered result.
func runAlertCreate(t *testing.T, jsonMode bool, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	cmd.Output = output.NewWithWriter(&outBuf, &outBuf, jsonMode, false)
	c := newCreateCmd()
	c.SetOut(&outBuf)
	c.SetErr(&errBuf)
	c.SetArgs(append([]string{"--name", "A", "--threshold", "95"}, args...))
	err = c.Execute()
	return outBuf.String(), errBuf.String(), err
}

func TestCreateAlertQualityRateWarn(t *testing.T) {
	counter, _ := countingStub(t)

	stdout, stderr, err := runAlertCreate(t, false, "--metric-type", "QUALITY_RATE")

	require.NoError(t, err)
	assert.Contains(t, stderr, "covers every job type")
	assert.Contains(t, stderr, "revenium jobs types guardrail set")
	assert.Equal(t, 1, strings.Count(stderr, "warning:"))
	assert.NotContains(t, stdout, "covers every job type")
	assert.Equal(t, 1, counter.count(), "the warning never refuses: the POST is still sent")
}

func TestCreateAlertQualityRateNoWarn(t *testing.T) {
	for name, args := range map[string][]string{
		"TASK_TYPE IS filter": {"--metric-type", "QUALITY_RATE", "--filter", "TASK_TYPE:IS:x"},
		"TASK_TYPE IN filter": {"--metric-type", "QUALITY_RATE", "--filter", "TASK_TYPE:IN:a,b"},
		"TOTAL_COST metric":   {"--metric-type", "TOTAL_COST"},
	} {
		t.Run(name, func(t *testing.T) {
			counter, _ := countingStub(t)
			_, stderr, err := runAlertCreate(t, false, args...)
			require.NoError(t, err)
			assert.NotContains(t, stderr, "covers every job type")
			assert.Equal(t, 1, counter.count())
		})
	}
}

func TestCreateAlertQualityRateWarnDryRun(t *testing.T) {
	counter, _ := countingStub(t)
	setDryRun(t)

	stdout, stderr, err := runAlertCreate(t, true, "--metric-type", "QUALITY_RATE")

	assert.Equal(t, 0, counter.count())
	require.NoError(t, err)
	assert.Contains(t, stderr, "covers every job type")
	var rendered map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &rendered), "stdout stays one JSON document")
	assert.Equal(t, true, rendered["dry_run"])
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

func TestCreateAlertQualityRateThresholdNote(t *testing.T) {
	sentThreshold := func(t *testing.T, raw []byte) interface{} {
		t.Helper()
		var body map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &body))
		return body["threshold"]
	}

	t.Run("unscoped", func(t *testing.T) {
		counter, raw := countingStub(t)
		_, stderr, err := runAlertCreate(t, false, "--metric-type", "QUALITY_RATE", "--threshold", "0.95")
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(stderr, "warning:"))
		assert.Equal(t, 1, noteLines(stderr))
		assert.Equal(t, 1, counter.count())
		assert.Equal(t, 0.95, sentThreshold(t, *raw), "the note never changes the threshold on the wire")
	})

	t.Run("scoped", func(t *testing.T) {
		counter, raw := countingStub(t)
		_, stderr, err := runAlertCreate(t, false,
			"--metric-type", "QUALITY_RATE", "--threshold", "0.95", "--filter", "TASK_TYPE:IS:x")
		require.NoError(t, err)
		assert.NotContains(t, stderr, "warning:")
		assert.Equal(t, 1, noteLines(stderr))
		assert.Equal(t, 1, counter.count())
		assert.Equal(t, 0.95, sentThreshold(t, *raw))
	})

	t.Run("percent typed", func(t *testing.T) {
		counter, _ := countingStub(t)
		_, stderr, err := runAlertCreate(t, false,
			"--metric-type", "QUALITY_RATE", "--threshold", "95", "--filter", "TASK_TYPE:IS:x")
		require.NoError(t, err)
		assert.Equal(t, 0, noteLines(stderr))
		assert.NotContains(t, stderr, "note:")
		assert.Equal(t, 1, counter.count())
	})

	t.Run("dry run, json", func(t *testing.T) {
		counter, _ := countingStub(t)
		setDryRun(t)
		stdout, stderr, err := runAlertCreate(t, true, "--metric-type", "QUALITY_RATE", "--threshold", "0.95")
		require.NoError(t, err)
		assert.Equal(t, 0, counter.count())
		assert.Equal(t, 1, noteLines(stderr))
		var rendered map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &rendered), "stdout is one JSON document")
		assert.Equal(t, true, rendered["dry_run"])
	})
}

func TestCreateAlertThresholdHelpStatesPercent(t *testing.T) {
	fl := newCreateCmd().Flags().Lookup("threshold")
	require.NotNil(t, fl)
	assert.Contains(t, fl.Usage, "a QUALITY_RATE threshold is a percent (95 = 95%)")
}
