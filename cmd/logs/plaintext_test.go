package logs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPlainTextDropsFormatCharacters: plainText drops Unicode format
// characters (bidi overrides and isolates, zero-width characters, the
// byte-order mark, the soft hyphen) as well as control characters, and keeps
// every other character.
func TestPlainTextDropsFormatCharacters(t *testing.T) {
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

// TestSystemListFormatCharsStripped: a server string cannot reorder or hide
// part of a table cell with a format character, and --json keeps the
// server's values exactly.
func TestSystemListFormatCharsStripped(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	const (
		operation = "AI_COMPLETION\u202eMETRIC"
		status    = "FAIL\u200bURE"
		details   = "ok \u202eFAILURE\u202c done"
	)
	row := systemLogRowLike(t, liveSystemLogRows(t)[1], map[string]interface{}{
		"id": "fmt-1", "operation": operation, "status": status, "details": details,
	})

	_, srv := newSystemLogStub(t, []map[string]interface{}{row})
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	assert.NotContains(t, stdout, "\u202e")
	assert.NotContains(t, stdout, "\u202c")
	assert.NotContains(t, stdout, "\u200b")
	rows := systemLogTableRows(t, stdout)
	require.Contains(t, rows, "fmt-1")
	cells := rows["fmt-1"]
	assert.Equal(t, "AI_COMPLETIONMETRIC", cells[systemLogColumn(t, "Operation")])
	assert.Equal(t, "FAILURE", cells[systemLogColumn(t, "Status")])
	assert.Equal(t, "ok FAILURE done", cells[systemLogColumn(t, "Details")])
	for i, cell := range cells {
		for _, r := range []string{"\u202e", "\u202c", "\u200b"} {
			assert.NotContains(t, cell, r, "column %s", systemLogTableDef.Headers[i])
		}
	}

	_, srv = newSystemLogStub(t, []map[string]interface{}{row})
	stdout, _, err = runSystemList(t, srv, true)
	require.NoError(t, err)
	got := systemLogJSONRows(t, stdout)
	require.Len(t, got, 1)
	assert.Equal(t, operation, got[0]["operation"], "--json keeps the server's value")
	assert.Equal(t, status, got[0]["status"])
	assert.Equal(t, details, got[0]["details"])
}
