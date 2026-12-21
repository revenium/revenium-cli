package logs

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// liveFailureDetails is the details text of the live
// AI_COMPLETION_METRIC_PROCESSING FAILURE row: a (reference: ...) value and no
// transactionId or traceId token.
const liveFailureDetails = "Error processing AI completion metric, please contact Revenium support! (reference: cron_2a5fc45db571_20260918_004309-94674)"

// rlo is U+202E RIGHT-TO-LEFT OVERRIDE, a format character.
const rlo = "\u202e"

// extractCase is one details input and the value an extractor must return.
type extractCase struct {
	in, want string
}

func runExtractCases(t *testing.T, extract func(string) string, cases []extractCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, extract(tc.in))
		})
	}
}

// TestExtractTransactionID: only an explicit transactionId= or transactionId:
// token is read, not after a letter, digit or underscore, case-sensitively,
// the first one only, without an opening quote or bracket and with trailing
// punctuation trimmed. An id longer than 255 characters, or one holding a
// control or format character, is never shown, and a later token never takes
// its place.
func TestExtractTransactionID(t *testing.T) {
	runExtractCases(t, extractTransactionID, []extractCase{
		{"transactionId=abc-123", "abc-123"},
		{"failed for transactionId: abc-123.", "abc-123"},
		{"(transactionId=abc-123)", "abc-123"},
		// An opening quote or bracket is not part of the id.
		{`x transactionId="abc"`, "abc"},
		{"transactionId='abc'", "abc"},
		{"transactionId=[abc]", "abc"},
		// A letter, digit or underscore before the token makes it another id.
		{"mytransactionId=abc", ""},
		{"_transactionId=abc", ""},
		{"1transactionId=abc", ""},
		{"upstream_transactionId=U transactionId=T", "T"},
		{"TransactionId=abc", ""},
		{"transactionId = abc", ""},
		{"transactionId=abc,traceId=t1", "abc"},
		{"transactionId=abc;x", "abc"},
		{"transactionId=abc:def", "abc"},
		{"transactionId=a transactionId=b", "a"},
		// A dot inside an id is kept; a sentence's full stop is not.
		{"transactionId=abc.def", "abc.def"},
		{"transactionId=abc. Next", "abc"},
		// An id is shown whole or not at all.
		{"transactionId=" + strings.Repeat("z", 255), strings.Repeat("z", 255)},
		{"transactionId=" + strings.Repeat("z", 255) + ".", strings.Repeat("z", 255)},
		{"transactionId=" + strings.Repeat("z", 256), ""},
		{"transactionId=" + strings.Repeat("z", 300), ""},
		{"transactionId=" + strings.Repeat("z", 200) + "." + strings.Repeat("z", 100), ""},
		// The limit counts characters, not bytes.
		{"transactionId=" + strings.Repeat("\u00e9", 200), strings.Repeat("\u00e9", 200)},
		{"transactionId=" + strings.Repeat("\u00e9", 255), strings.Repeat("\u00e9", 255)},
		{"transactionId=" + strings.Repeat("\u00e9", 256), ""},
		{"transactionId=abc" + rlo + "def", ""},
		{"transactionId=abc" + rlo, ""},
		// The first token decides: an over-long id does not hand the column
		// to a later token.
		{"transactionId=" + strings.Repeat("z", 300) + " transactionId=FAKE", ""},
		// Nor does a first id holding a control or format character, or an
		// empty first id.
		{"transactionId=abc" + rlo + " transactionId=FAKE", ""},
		{"transactionId=abc\x01 transactionId=FAKE", ""},
		{"transactionId=abc\x7f transactionId=FAKE", ""},
		{"transactionId=, transactionId=FAKE", ""},
		{"Error processing AI completion metric, please contact Revenium support! (reference: 20260918_010009_a28965-64135)", ""},
		{"Created job 'rev33-fire-20261104020538-lo2'", ""},
		{liveFailureDetails, ""},
	})
}

// TestExtractTraceID: the transaction id rules, with the literal traceId.
func TestExtractTraceID(t *testing.T) {
	runExtractCases(t, extractTraceID, []extractCase{
		{"traceId=t1", "t1"},
		{"traceId: t1.", "t1"},
		{"(traceId=t1)", "t1"},
		{"mytraceId=t1", ""},
		{"retry of parent_traceId=PARENT", ""},
		{"parent_traceId=P traceId=T", "T"},
		{`traceId="t1"`, "t1"},
		{"TraceId=t1", ""},
		{"transactionId=a,traceId=t1", "t1"},
		{"traceId=a traceId=b", "a"},
		{"traceId=" + strings.Repeat("z", 256), ""},
		{"traceId=" + strings.Repeat("\u00e9", 200), strings.Repeat("\u00e9", 200)},
		{"traceId=" + strings.Repeat("\u00e9", 256), ""},
		{"traceId=t1" + rlo + " traceId=FAKE", ""},
		{"traceId=t1\x01 traceId=FAKE", ""},
		{liveFailureDetails, ""},
	})
}

// TestSystemListLaterTokenNeverFillsIDColumns: in a table, a first id holding
// a control or format character leaves the Transaction ID and Trace ID cells
// blank; a later planted token never fills them. A plain first id still shows.
func TestSystemListLaterTokenNeverFillsIDColumns(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	base := liveSystemLogRows(t)[1]
	spoofed := systemLogRowLike(t, base, map[string]interface{}{
		"id":      "tok-1",
		"details": "transactionId=abc\u202e transactionId=FAKE traceId=t1\x01 traceId=FAKE2",
	})
	plain := systemLogRowLike(t, base, map[string]interface{}{
		"id":      "tok-2",
		"details": "transactionId=T1 traceId=R1",
	})

	_, srv := newSystemLogStub(t, []map[string]interface{}{spoofed, plain})
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	rows := systemLogTableRows(t, stdout)
	txCol, traceCol := systemLogColumn(t, "Transaction ID"), systemLogColumn(t, "Trace ID")

	require.Contains(t, rows, "tok-1")
	assert.Equal(t, "", rows["tok-1"][txCol])
	assert.Equal(t, "", rows["tok-1"][traceCol])

	require.Contains(t, rows, "tok-2")
	assert.Equal(t, "T1", rows["tok-2"][txCol])
	assert.Equal(t, "R1", rows["tok-2"][traceCol])
}

// TestExtractReference: the value inside (reference: X), only when it is one
// word with no brackets.
func TestExtractReference(t *testing.T) {
	runExtractCases(t, extractReference, []extractCase{
		{"Error processing AI completion metric, please contact Revenium support! (reference: 20260918_010009_a28965-64135)", "20260918_010009_a28965-64135"},
		{"Error processing AI completion metric, please contact Revenium support! (reference: cron_2a5fc45db571_20260918_004309-94674)", "cron_2a5fc45db571_20260918_004309-94674"},
		{"Error processing AI completion metric, please contact Revenium support! (reference: req_011CgfBD564QJhVPnqCykP8E)", "req_011CgfBD564QJhVPnqCykP8E"},
		{"No subscriber credential found for source UNCLASSIFIED and Default combination", ""},
		{"(reference: )", ""},
		{"(reference: a b)", ""},
	})

	t.Run("the live capture's rows", func(t *testing.T) {
		want := map[string]string{
			"o43jG3n":     "",
			liveFailureID: "cron_2a5fc45db571_20260918_004309-94674",
			"m8BAmm2":     "",
			"eNeY1Jq":     "",
		}
		live := liveSystemLogRows(t)
		assert.Len(t, live, len(want))
		for _, m := range live {
			id := str(m, "id")
			w, ok := want[id]
			if assert.True(t, ok, "unexpected capture row %s", id) {
				assert.Equal(t, w, extractReference(str(m, "details")), "row %s", id)
			}
		}
	})
}
