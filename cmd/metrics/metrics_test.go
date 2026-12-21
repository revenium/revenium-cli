package metrics

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	"github.com/revenium/revenium-cli/internal/output"
)

func TestBuildPath_Defaults(t *testing.T) {
	// Reset flags to trigger 24h default
	fromFlag = ""
	toFlag = ""

	path := buildPath("/v2/api/sources/metrics/ai")
	assert.Contains(t, path, "/v2/api/sources/metrics/ai?")
	assert.Contains(t, path, "startDate=")
	assert.Contains(t, path, "endDate=")
}

func TestBuildPath_WithFlags(t *testing.T) {
	fromFlag = "2024-01-01T00:00:00Z"
	toFlag = "2024-01-31T23:59:59Z"
	defer func() { fromFlag = ""; toFlag = "" }()

	path := buildPath("/v2/api/sources/metrics/ai")
	assert.Contains(t, path, "startDate=2024-01-01T00%3A00%3A00Z")
	assert.Contains(t, path, "endDate=2024-01-31T23%3A59%3A59Z")
}

func TestBuildPath_OnlyFrom(t *testing.T) {
	fromFlag = "2024-01-01T00:00:00Z"
	toFlag = ""
	defer func() { fromFlag = "" }()

	path := buildPath("/v2/api/sources/metrics/ai")
	assert.Contains(t, path, "startDate=2024-01-01T00%3A00%3A00Z")
	// Only --from set, no endDate
	assert.False(t, strings.Contains(path, "endDate="))
}

func TestBuildPath_OmitDefaultWindow(t *testing.T) {
	setWindow(t, "", "")
	base := "/v2/api/sources/metrics/ai/completions"

	assert.Equal(t, base, buildPath(base, omitDefaultWindow), "no --from/--to and the option: no window at all")

	withDefault := buildPath(base)
	assert.Contains(t, withDefault, base+"?")
	assert.Contains(t, withDefault, "startDate=")
	assert.Contains(t, withDefault, "endDate=")
}

func TestBuildPath_OmitDefaultWindowKeepsExplicit(t *testing.T) {
	base := "/v2/api/sources/metrics/ai/completions"

	t.Run("from only", func(t *testing.T) {
		setWindow(t, "2024-01-01T00:00:00Z", "")
		path := buildPath(base, omitDefaultWindow)
		assert.Equal(t, base+"?startDate=2024-01-01T00%3A00%3A00Z", path)
	})

	t.Run("from and to", func(t *testing.T) {
		setWindow(t, "2024-01-01T00:00:00Z", "2024-01-31T23:59:59Z")
		path := buildPath(base, omitDefaultWindow)
		assert.Equal(t, base+"?startDate=2024-01-01T00%3A00%3A00Z&endDate=2024-01-31T23%3A59%3A59Z", path)
	})
}

// emptyMetricsPage is an empty HAL list page the list client accepts as "no
// rows". fixtureMetricsResponse is not one: it exists for handlers a test
// expects never to reach, and the client rejects its shape.
const emptyMetricsPage = `{"page":{"size":100,"totalElements":0,"totalPages":0,"number":0}}`

// TestSiblingMetricsStillSendStartDate runs each metrics command that shares
// buildPath with no --from/--to and checks every request it sends. These
// endpoints honour startDate/endDate and know nothing of `period`, so a change
// to the shared window helper that drops the dates or adds a period would
// silently change what each of them returns.
func TestSiblingMetricsStillSendStartDate(t *testing.T) {
	siblings := []struct {
		name string
		ctor func() *cobra.Command
	}{
		{"ai", newAICmd},
		{"completions", newCompletionsCmd},
		{"audio", newAudioCmd},
		{"image", newImageCmd},
		{"video", newVideoCmd},
		{"tool-events", newToolEventsCmd},
	}
	for _, s := range siblings {
		t.Run(s.name, func(t *testing.T) {
			setWindow(t, "", "")

			var mu sync.Mutex
			var queries []url.Values
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				queries = append(queries, r.URL.Query())
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(emptyMetricsPage))
			}))
			t.Cleanup(srv.Close)

			prevClient, prevOutput := cmd.APIClient, cmd.Output
			t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

			var out bytes.Buffer
			cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
			cmd.Output = output.NewWithWriter(&out, &out, false, false)

			c := s.ctor()
			c.SilenceUsage = true
			c.SilenceErrors = true
			c.SetOut(&out)
			c.SetErr(&out)
			c.SetArgs([]string{})
			require.NoError(t, c.Execute(), "metrics %s failed: %s", s.name, out.String())

			mu.Lock()
			defer mu.Unlock()
			require.NotEmpty(t, queries, "metrics %s sent no request", s.name)
			const why = "the sibling metrics endpoints honour startDate/endDate, so the shared window helper must keep sending them"
			for i, q := range queries {
				assert.NotEmpty(t, q.Get("startDate"), "metrics %s request %d has no startDate: %s", s.name, i, why)
				assert.NotEmpty(t, q.Get("endDate"), "metrics %s request %d has no endDate: %s", s.name, i, why)
				assert.False(t, q.Has("period"), "metrics %s request %d sent period=%q: %s, never period", s.name, i, q.Get("period"), why)
			}
		})
	}
}

func TestSquadCell(t *testing.T) {
	tests := []struct {
		name     string
		row      map[string]interface{}
		expected string
	}{
		{"squadName present", map[string]interface{}{"squadName": "Loan Processing", "squadId": "sq-1"}, "Loan Processing"},
		{"squadId only", map[string]interface{}{"squadId": "sq-1"}, "sq-1"},
		{"neither present", map[string]interface{}{}, ""},
		{"squadName empty string falls back to squadId", map[string]interface{}{"squadName": "", "squadId": "sq-2"}, "sq-2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, squadCell(tc.row))
		})
	}
}

func TestFilterBySquadID(t *testing.T) {
	metrics := []map[string]interface{}{
		{"id": "1", "squadId": "sq-a"},
		{"id": "2", "squadId": "sq-b"},
		{"id": "3", "squadId": "sq-a"},
		{"id": "4"},
	}

	filtered := filterBySquadID(metrics, "sq-a")
	assert.Len(t, filtered, 2)
	assert.Equal(t, "1", filtered[0]["id"])
	assert.Equal(t, "3", filtered[1]["id"])
}

func TestFilterBySquadID_NoMatch(t *testing.T) {
	metrics := []map[string]interface{}{
		{"id": "1", "squadId": "sq-a"},
	}
	filtered := filterBySquadID(metrics, "sq-does-not-exist")
	assert.Empty(t, filtered)
}

func TestFormatNumber(t *testing.T) {
	tests := []struct {
		input    float64
		expected string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1,000"},
		{1234567, "1,234,567"},
		{-1234, "-1,234"},
	}
	for _, tc := range tests {
		t.Run(tc.expected, func(t *testing.T) {
			assert.Equal(t, tc.expected, formatNumber(tc.input))
		})
	}
}
