package errors

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestAPIErrorError(t *testing.T) {
	err := &APIError{
		StatusCode: 401,
		Message:    "unauthorized",
		Body:       `{"error":"invalid key"}`,
	}
	require.Equal(t, "unauthorized", err.Error())
}

func TestAPIErrorVerboseError(t *testing.T) {
	err := &APIError{
		StatusCode: 404,
		Message:    "not found",
		Body:       `{"error":"resource missing"}`,
		DiagnosticHeaders: []DiagnosticHeader{
			{Name: "x-amzn-requestid", Value: "11111111-2222-3333-4444-555555555555"},
			{Name: "x-amz-apigw-id", Value: "Abc123="},
		},
	}
	verbose := err.VerboseError()
	require.Equal(t,
		"< x-amzn-requestid: 11111111-2222-3333-4444-555555555555\n"+
			"< x-amz-apigw-id: Abc123=\n"+
			"< Body: {\"error\":\"resource missing\"}\n",
		verbose)
	require.NotContains(t, verbose, "not found")
}

func TestRenderError(t *testing.T) {
	result := RenderError("something went wrong")
	require.NotEmpty(t, result)
	require.Contains(t, result, "something went wrong")
}

// runeStr builds a one-rune string at runtime, so no control byte sits in the source.
func runeStr(code rune) string { return string(code) }

func TestSanitizeBody(t *testing.T) {
	exactSecret := "plain-" + strings.Repeat("y", 10) + "W8z2"
	truncMarker := " … (truncated"

	equals := func(want string) func(*testing.T, string) {
		return func(t *testing.T, got string) { require.Equal(t, want, got) }
	}
	lacks := func(s string) func(*testing.T, string) {
		return func(t *testing.T, got string) { require.NotContains(t, got, s) }
	}

	tests := []struct {
		name    string
		body    string
		secrets []string
		check   func(*testing.T, string)
	}{
		{"exact secret masked to last four", `{"echo":"` + exactSecret + `"}`, []string{exactSecret}, equals(`{"echo":"****W8z2"}`)},
		{"short secret ignored", `{"monkey":"key"}`, []string{"key"}, equals(`{"monkey":"key"}`)},
		{"metering key", `id=rev_mk_ABCDEFGHIJ`, nil, equals(`id=rev_mk_****`)},
		{"sk key", `use sk-ABCDEFGHIJKL now`, nil, equals(`use sk-**** now`)},
		{"bearer token", `Authorization: Bearer abc.def.ghi`, nil, lacks("abc.def.ghi")},
		{"apiKey field", `{"apiKey":"v4lue123"}`, nil, lacks("v4lue123")},
		{"x-api-key field", `{"x-api-key": "v4lue123"}`, nil, lacks("v4lue123")},
		{"password pair", `password=v4lue123`, nil, lacks("v4lue123")},
		{"client_secret field", `{"client_secret":"v4lue123"}`, nil, lacks("v4lue123")},
		{"accessToken field", `{"accessToken":"v4lue123"}`, nil, lacks("v4lue123")},
		{"look-alike totalTokens", `{"totalTokens": 5}`, nil, equals(`{"totalTokens": 5}`)},
		{"look-alike tokenType", `{"tokenType": "Bearer"}`, nil, equals(`{"tokenType": "Bearer"}`)},
		{"look-alike apiKeyId", `{"apiKeyId": "abc"}`, nil, equals(`{"apiKeyId": "abc"}`)},
		{
			"control runes stripped, newline and tab kept",
			"a" + runeStr(0x1b) + "b" + runeStr(0x07) + "c" + runeStr(0x0d) + "d" + runeStr(0x7f) + "e" + runeStr(0x9b) + "f\ng\th",
			nil,
			equals("abcdef\ng\th"),
		},
		{
			"large body truncated with raw length",
			strings.Repeat("a", 5120),
			nil,
			func(t *testing.T, got string) {
				i := strings.Index(got, truncMarker)
				require.GreaterOrEqual(t, i, 0, "truncation note missing")
				require.LessOrEqual(t, i, MaxVerboseBodyBytes)
				require.True(t, strings.HasSuffix(got, "(truncated, 5120 bytes)"), got[i:])
			},
		},
		{
			"truncation on a rune boundary",
			strings.Repeat("a", 4095) + "é" + "more text",
			nil,
			func(t *testing.T, got string) {
				require.True(t, utf8.ValidString(got))
				require.Contains(t, got, truncMarker)
			},
		},
		{"empty body", "", nil, equals("")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.check(t, SanitizeBody(tt.body, tt.secrets...))
		})
	}
}

func TestSanitizeBodyMasksBeforeTruncating(t *testing.T) {
	secret := "straddle-" + strings.Repeat("k", 23)
	body := strings.Repeat("a", 4090) + secret + "tail"
	got := SanitizeBody(body, secret)
	require.NotContains(t, got, "stradd")
	require.Contains(t, got, "(truncated, 4126 bytes)")
}

func TestSanitizeHeaderValue(t *testing.T) {
	got := SanitizeHeaderValue("a" + runeStr(0x1b) + "b\nc\td" + runeStr(0x7f) + "e" + runeStr(0x9b) + "f" + runeStr(0x0d))
	require.Equal(t, "abcdef", got)

	long := "a" + strings.Repeat("é", 149) + "a" // 300 bytes; byte 128 is mid-rune
	require.Len(t, long, 300)
	capped := SanitizeHeaderValue(long)
	require.LessOrEqual(t, len(capped), 128)
	require.Len(t, capped, 127)
	require.True(t, utf8.ValidString(capped))
	require.True(t, strings.HasPrefix(long, capped))
}

func TestVerboseErrorNeverEmitsRawSecret(t *testing.T) {
	key := "sentinel-" + strings.Repeat("z", 23) + "M3p8"
	withKey := &APIError{
		StatusCode:        500,
		Message:           "Revenium API error. Try again later or contact support.",
		Body:              `{"echo":"` + key + `"}`,
		DiagnosticHeaders: []DiagnosticHeader{{Name: "x-amzn-errortype", Value: key}},
	}
	out := withKey.VerboseError(key)
	require.NotContains(t, out, key)
	require.Contains(t, out, "****M3p8")
	require.NotContains(t, out, withKey.Message)

	noSecrets := &APIError{StatusCode: 500, Message: "boom", Body: `auth: Bearer tok3n-value-123` + runeStr(0x1b)}
	out = noSecrets.VerboseError()
	require.NotContains(t, out, "tok3n-value-123")
	require.NotContains(t, out, runeStr(0x1b))
	require.NotContains(t, out, "boom")
}

func TestVerboseErrorEmptyBody(t *testing.T) {
	e := &APIError{StatusCode: 404, Message: "Resource not found."}
	require.Equal(t, "< Body: (empty)\n", e.VerboseError())
}
