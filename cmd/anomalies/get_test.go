package anomalies

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetAnomaly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources/ai/anomaly/anom-1", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-1", "name": "High Cost Alert", "label": "High Cost Alert", "enabled": true, "filters": null, "minSampleCount": null, "created": "2026-10-01T10:00:00Z"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newGetCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"anom-1"})
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "anom-1")
	assert.Contains(t, out, "High Cost Alert")
}

func TestGetAnomalyJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-1", "name": "High Cost Alert", "label": "High Cost Alert", "enabled": true, "filters": [{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"}], "minSampleCount": 30, "created": "2026-10-01T10:00:00Z"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, true, false)

	c := newGetCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"anom-1"})
	err := c.Execute()

	require.NoError(t, err)
	var result map[string]interface{}
	err = json.Unmarshal(buf.Bytes(), &result)
	require.NoError(t, err)
	assert.Equal(t, "anom-1", result["id"])
	assert.Equal(t, "High Cost Alert", result["label"])
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
	}, result["filters"])
	assert.Equal(t, float64(30), result["minSampleCount"])
	assert.NotContains(t, result, "Min Samples", "--json stays the server resource, not table cells")
}

func TestGetAnomalyRendersScope(t *testing.T) {
	for name, tc := range map[string]struct {
		doc, want, notWant string
	}{
		"name wins over label": {
			doc:     `{"id": "anom-1", "name": "Name Field", "label": "Label Field", "enabled": true}`,
			want:    "Name Field",
			notWant: "Label Field",
		},
		"label when name absent": {
			doc:  `{"id": "anom-1", "label": "Label Field", "enabled": false}`,
			want: "Label Field",
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.doc)
			}))
			defer srv.Close()

			var buf bytes.Buffer
			cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
			cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

			c := newGetCmd()
			c.SetOut(&buf)
			c.SetArgs([]string{"anom-1"})
			require.NoError(t, c.Execute())

			out := buf.String()
			assert.Contains(t, out, tc.want)
			if tc.notWant != "" {
				assert.NotContains(t, out, tc.notWant)
			}
		})
	}
}
