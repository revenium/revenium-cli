package metrics

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTracesPlainTextDropsFormatCharacters: plainText drops Unicode format
// characters (bidi overrides and isolates, zero-width characters, the
// byte-order mark, the soft hyphen) as well as control characters, and keeps
// every other character.
func TestTracesPlainTextDropsFormatCharacters(t *testing.T) {
	cases := []struct{ in, want string }{
		{"ok \u202eFAILURE\u202c \u200b\u2066x\u2069", "ok FAILURE x"},
		{"\ufeffid", "id"},
		{"a\u200fb", "ab"},
		{"soft\u00adhyphen", "softhyphen"},
		{"a\u2067b\u2068c", "abc"},
		{"evil\x1b[31mred\x07", "evil[31mred"},
		{"h\u00e9llo w\u00f6rld \u2713", "h\u00e9llo w\u00f6rld \u2713"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			assert.Equal(t, tc.want, plainText(tc.in), "input %q", tc.in)
		})
	}
}

// TestTracesFormatCharsStripped: a server string cannot reorder or hide part
// of a traces table cell with a format character, and --json keeps the
// server's values exactly.
func TestTracesFormatCharsStripped(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	const (
		agent  = "ag\u202eent"
		status = "SUC\u200bCESS"
	)
	row := traceRowLike(t, liveTraceRows(t)[0], map[string]interface{}{
		"id": "fmt-1", "agent": agent, "status": status,
	})

	_, srv := newTracesStub(t, []map[string]interface{}{row})
	stdout, _, err := runTraces(t, srv, false)
	require.NoError(t, err)
	assert.NotContains(t, stdout, "\u202e")
	assert.NotContains(t, stdout, "\u200b")
	rows := traceTableRows(t, stdout)
	require.Contains(t, rows, "fmt-1")
	assert.Equal(t, "agent", rows["fmt-1"][traceColumn(t, "Agent")])
	assert.Equal(t, "SUCCESS", rows["fmt-1"][traceColumn(t, "Status")])

	_, srv = newTracesStub(t, []map[string]interface{}{row})
	stdout, _, err = runTraces(t, srv, true)
	require.NoError(t, err)
	var got []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	require.Len(t, got, 1)
	assert.Equal(t, agent, got[0]["agent"], "--json keeps the server's value")
	assert.Equal(t, status, got[0]["status"])
}
