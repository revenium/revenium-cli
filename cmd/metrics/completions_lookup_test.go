package metrics

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "github.com/revenium/revenium-cli/internal/errors"
)

func TestIsEventUUID(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"3f1c2a9e-b4b7-4c1a-8a2f-0123456789ab", true},
		{"3F1C2A9E-B4B7-4C1A-8A2F-0123456789AB", true},
		{"3f1C2a9E-b4B7-4c1A-8A2f-0123456789aB", true},
		{"3f1c2a9eb4b74c1a8a2f0123456789ab", false},
		{"{3f1c2a9e-b4b7-4c1a-8a2f-0123456789ab}", false},
		{"3f1c2a9e-b4b7-4c1a-8a2f-0123456789ab ", false},
		{"3f1c2a9e-b4b7-4c1a-8a2f-0123456789ag", false},
		{"gen-dec-1793577161-X9nPLpQsc0bv5lPy09bX", false},
		{"l3KWol", false},
	} {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, isEventUUID(tc.in))
		})
	}
}

// candidateLines returns the refusal's candidate lines: indented, and not the
// "and N more" tail.
func candidateLines(msg string) []string {
	var out []string
	for _, l := range strings.Split(msg, "\n") {
		if strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "  and ") {
			out = append(out, l)
		}
	}
	return out
}

func TestCompletionAmbiguityCapsAt20(t *testing.T) {
	rows := make([]map[string]interface{}, 25)
	for i := range rows {
		rows[i] = completionRow(fmt.Sprintf("h%02d", i), "txn-many", "", "2026-11-01T10:00:00Z", "m", "p", 0.001, "")
	}
	err := completionAmbiguity("txn-many", rows)
	require.Error(t, err)
	msg := err.Error()

	lines := strings.Split(msg, "\n")
	assert.True(t, strings.HasPrefix(lines[0], "25 completions share"), "first line states the full count: %q", lines[0])
	cands := candidateLines(msg)
	assert.Len(t, cands, maxCandidates)
	assert.Contains(t, cands[0], "h00")
	assert.Contains(t, cands[maxCandidates-1], "h19")
	assert.NotContains(t, msg, "h20")
	assert.Contains(t, lines, "  and 5 more")
	assert.NotContains(t, msg, "…", "the tail is ASCII")
}

func TestCompletionAmbiguitySanitizes(t *testing.T) {
	clean := completionRow("hX1xxx", "txn-x", "", "2026-11-01T10:00:00Z", "plain", "p", 0.001, "")
	evil := completionRow("hY2yyy", "txn-x", "", "2026-11-01T10:00:01Z", "evil\x1b[31mred\nmore", strings.Repeat("p", 200), 0.001, "")

	cleanMsg := completionAmbiguity("txn-x", []map[string]interface{}{clean, clean}).Error()
	msg := completionAmbiguity("txn-x", []map[string]interface{}{clean, evil}).Error()

	assert.NotContains(t, msg, "\x1b", "no ESC byte reaches the terminal")
	assert.Equal(t, strings.Count(cleanMsg, "\n"), strings.Count(msg, "\n"),
		"an injected newline must not add a line")
	assert.Contains(t, msg, "evil[31mredmore")
	assert.Contains(t, msg, strings.Repeat("p", 128))
	assert.NotContains(t, msg, strings.Repeat("p", 129), "the provider cell is capped at 128 bytes")
}

func TestCompletionAmbiguityKeepsServerOrder(t *testing.T) {
	a := completionRow("hA1aaa", "t", "", "2026-11-01T10:00:03Z", "m", "p", 0, "")
	b := completionRow("hB2bbb", "t", "", "2026-11-01T10:00:02Z", "m", "p", 0, "")
	c := completionRow("hC3ccc", "t", "", "2026-11-01T10:00:01Z", "m", "p", 0, "")

	cands := candidateLines(completionAmbiguity("t", []map[string]interface{}{c, a, b}).Error())
	require.Len(t, cands, 3)
	assert.Contains(t, cands[0], "hC3ccc")
	assert.Contains(t, cands[1], "hA1aaa")
	assert.Contains(t, cands[2], "hB2bbb")
}

func TestIsHashedIDMiss(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"404", &apierrors.APIError{StatusCode: 404, Message: "Resource not found."}, true},
		{"400", &apierrors.APIError{StatusCode: 400, Message: "Failed to decode hashed Id: [x]"}, true},
		{"wrapped 400", fmt.Errorf("get: %w", &apierrors.APIError{StatusCode: 400}), true},
		{"500", &apierrors.APIError{StatusCode: 500}, false},
		{"403", &apierrors.APIError{StatusCode: 403}, false},
		{"validation", &apierrors.ValidationError{Message: "no"}, false},
		{"plain", errors.New("could not connect"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isHashedIDMiss(tc.err))
		})
	}
}

func TestShellQuote(t *testing.T) {
	for _, s := range []string{sharedTxID, "l3KWol", "txn/abc@x:1+2,3.4_5"} {
		t.Run("plain "+s, func(t *testing.T) {
			assert.Equal(t, s, shellQuote(s), "a value made only of safe characters is printed as is")
		})
	}
	assert.Equal(t, "''", shellQuote(""))
	for _, s := range []string{"txn 1", "a;b", "$(touch pwned)", "order#42", "run-50%", "=x", "~x", "café"} {
		t.Run("quoted "+s, func(t *testing.T) {
			assert.Equal(t, "'"+s+"'", shellQuote(s))
		})
	}
	assert.Equal(t, `'it'\''s'`, shellQuote("it's"))
}

// TestShellQuoteRoundTrip runs each quoted value through sh and checks that
// it comes back unchanged as one word, and that nothing in it ran.
func TestShellQuoteRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on PATH")
	}
	dir := t.TempDir()
	for _, s := range []string{
		"txn 1",
		"a;touch pwned1",
		"$(touch pwned2)",
		"`touch pwned3`",
		"it's",
		`a"b`,
		`a\b`,
		"a|cat",
		"a>out.txt",
		"a&&true",
		"~x",
		"=x",
		"-n",
		sharedTxID,
	} {
		c := exec.Command("sh", "-c", "printf '%s' "+shellQuote(s))
		c.Dir = dir
		out, err := c.Output()
		require.NoError(t, err, "value %q", s)
		assert.Equal(t, s, string(out), "value %q", s)
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "no part of any value ran as a command")
}

func TestCompletionAmbiguitySuggestsQuotedID(t *testing.T) {
	rows := func(txID string) []map[string]interface{} {
		return []map[string]interface{}{
			completionRow("hS1sss", txID, "", "2026-11-01T10:00:02Z", "m", "p", 0.001, ""),
			completionRow("hS2sss", txID, "", "2026-11-01T10:00:01Z", "m", "p", 0.001, ""),
		}
	}

	msg := completionAmbiguity("txn 1", rows("txn 1")).Error()
	lines := strings.Split(msg, "\n")
	assert.Equal(t, `Run "revenium metrics completions get <hashed-id>" with an id above for one record, `+
		`or "revenium metrics completions --transaction-id 'txn 1' --json" for all of them as data.`, lines[len(lines)-1])
	assert.Contains(t, lines[0], `2 completions share transactionId "txn 1"`, "the header keeps Go quoting")

	assert.Contains(t, completionAmbiguity("a;b", rows("a;b")).Error(), `--transaction-id 'a;b' --json`)
	assert.Contains(t, completionAmbiguity("it's", rows("it's")).Error(), `--transaction-id 'it'\''s' --json`)
	assert.Contains(t, completionAmbiguity("txn-1", rows("txn-1")).Error(), `--transaction-id txn-1 --json`)
}

func TestCanBeHashedID(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"l3KWol", true},
		{"hD4ddd", true},
		{"txn/abc", true},
		{"txn-d-only", true},
		{"a?b", false},
		{"a&b", false},
		{"a#b", false},
		{"50%", false},
		{"../x", false},
		{`..\x`, false},
		{"", false},
		{"a\x1bb", false},
		{"reference-data", false},
		{"export", false},
		{".", false},
		{"..", false},
	} {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, canBeHashedID(tc.in))
		})
	}
}

func TestKeepExactID(t *testing.T) {
	row := func(id string, fields map[string]interface{}) map[string]interface{} {
		r := map[string]interface{}{"id": id}
		for k, v := range fields {
			r[k] = v
		}
		return r
	}
	ids := func(rows []map[string]interface{}) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = str(r, "id")
		}
		return out
	}

	t.Run("transactionId byte for byte", func(t *testing.T) {
		rows := []map[string]interface{}{
			row("k1", map[string]interface{}{"transactionId": "txn-1"}),
			row("k2", map[string]interface{}{"transactionId": "TXN-1"}),
			row("k3", map[string]interface{}{"transactionId": "txn-1 "}),
			row("k4", map[string]interface{}{"transactionId": "txn-10"}),
			row("k5", nil),
			row("k6", map[string]interface{}{"transactionId": nil}),
			row("k7", map[string]interface{}{"transactionId": "txn-1"}),
		}
		got := keepExactID(rows, "transactionId", "txn-1")
		assert.Equal(t, []string{"k1", "k7"}, ids(got), "no case folding, no trimming, no prefix match")
		assert.Equal(t, []string{"k1", "k2", "k3", "k4", "k5", "k6", "k7"}, ids(rows), "the input is left as it was")
	})

	t.Run("traceId", func(t *testing.T) {
		rows := []map[string]interface{}{
			row("t1", map[string]interface{}{"traceId": "trace-a", "transactionId": "trace-b"}),
			row("t2", map[string]interface{}{"traceId": "trace-b", "transactionId": "trace-a"}),
			row("t3", map[string]interface{}{"traceId": "Trace-B"}),
		}
		assert.Equal(t, []string{"t2"}, ids(keepExactID(rows, "traceId", "trace-b")))
	})

	t.Run("empty input", func(t *testing.T) {
		assert.Len(t, keepExactID(nil, "transactionId", "txn-1"), 0)
		assert.Len(t, keepExactID([]map[string]interface{}{}, "transactionId", "txn-1"), 0)
	})
}
