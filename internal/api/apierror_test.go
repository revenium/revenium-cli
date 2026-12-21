package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureStderr runs fn with os.Stderr redirected to a pipe and returns what
// fn wrote there. A goroutine drains the pipe while fn runs, so output larger
// than the pipe buffer cannot deadlock the test.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)

	old := os.Stderr
	os.Stderr = w

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(done)
	}()

	defer func() {
		os.Stderr = old
	}()
	fn()
	_ = w.Close()
	os.Stderr = old
	<-done
	_ = r.Close()
	return buf.String()
}

// sentinelKey is a low-entropy configured key built at runtime. It matches
// none of the credential-shape patterns, so only exact-secret masking can hide
// it.
func sentinelKey() string {
	return "sentinel-" + strings.Repeat("x", 23) + "Q7k9"
}

// bodyLine returns the `< Body: ` line of a verbose error block, or "".
func bodyLine(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "< Body: ") {
			return line
		}
	}
	return ""
}

const cannedServerError = "Revenium API error. Try again later or contact support."

// echoingServer returns a 500 stub that sets two diagnostic headers and a
// Set-Cookie header, and whose body echoes key, a bearer token and an OSC
// title escape built from raw ESC and BEL runes.
func echoingServer(key string) *httptest.Server {
	esc := string(rune(0x1b)) + "]0;pwn" + string(rune(0x07))
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-amzn-requestid", "11111111-2222-3333-4444-555555555555")
		w.Header().Set("x-amz-apigw-id", "Abc123=")
		w.Header().Set("Set-Cookie", "session=must-not-print")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `{"error":"boom","echo":"%s","auth":"Bearer abc.def.ghi","esc":"%s"}`, key, esc)
	}))
}

func TestVerboseErrorMasksSentinelKeyIn500Body(t *testing.T) {
	key := sentinelKey()
	srv := echoingServer(key)
	defer srv.Close()

	var err error
	stderr := captureStderr(t, func() {
		c := NewClient(srv.URL, key, "", "", "", true)
		err = c.Do(context.Background(), http.MethodGet, "/x", nil, nil)
	})

	require.Error(t, err)
	assert.Equal(t, cannedServerError, err.Error())

	assert.Contains(t, stderr, "< x-amzn-requestid: 11111111-2222-3333-4444-555555555555")
	assert.Contains(t, stderr, "< x-amz-apigw-id: Abc123=")
	assert.Contains(t, stderr, `"error":"boom"`)
	// The request echo line already shows the masked key, so check the body
	// line itself carries the masked echo.
	assert.Contains(t, bodyLine(stderr), `"echo":"****`+key[len(key)-4:]+`"`)

	assert.NotContains(t, stderr, key)
	assert.NotContains(t, stderr, "abc.def.ghi")
	assert.NotContains(t, stderr, "Set-Cookie")
	assert.NotContains(t, stderr, "session=")
	assert.NotContains(t, stderr, string(rune(0x1b)))
	assert.NotContains(t, stderr, string(rune(0x07)))
}

func TestNonVerboseDoErrorWritesNothing(t *testing.T) {
	key := sentinelKey()
	srv := echoingServer(key)
	defer srv.Close()

	var err error
	stderr := captureStderr(t, func() {
		c := NewClient(srv.URL, key, "", "", "", false)
		err = c.Do(context.Background(), http.MethodGet, "/x", nil, nil)
	})

	require.Error(t, err)
	assert.Equal(t, cannedServerError, err.Error())
	assert.Equal(t, "", stderr)
}

// keyEchoServer returns a 500 stub that sets x-amzn-requestid and echoes key
// in its JSON body.
func keyEchoServer(key string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-amzn-requestid", "22222222-3333-4444-5555-666666666666")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `{"error":"boom","echo":"%s"}`, key)
	}))
}

func assertMaskedVerboseBlock(t *testing.T, stderr, key string) {
	t.Helper()
	assert.Contains(t, stderr, "< x-amzn-requestid: 22222222-3333-4444-5555-666666666666")
	assert.NotContains(t, stderr, key)
	assert.Contains(t, bodyLine(stderr), `"echo":"****`+key[len(key)-4:]+`"`)
}

func TestVerboseErrorDoDownload(t *testing.T) {
	key := sentinelKey()
	srv := keyEchoServer(key)
	defer srv.Close()

	var err error
	stderr := captureStderr(t, func() {
		c := NewClient(srv.URL, key, "", "", "", true)
		_, err = c.DoDownload(context.Background(), "/invoice.pdf")
	})

	require.Error(t, err)
	assert.Equal(t, cannedServerError, err.Error())
	assertMaskedVerboseBlock(t, stderr, key)
}

func TestVerboseErrorDoUploadBinary(t *testing.T) {
	key := sentinelKey()
	srv := keyEchoServer(key)
	defer srv.Close()

	var err error
	stderr := captureStderr(t, func() {
		c := NewClient(srv.URL, key, "", "", "", true)
		err = c.DoUploadBinary(context.Background(), "/logo", "logo.png", []byte("png"), "image/png")
	})

	require.Error(t, err)
	assert.Equal(t, cannedServerError, err.Error())
	assertMaskedVerboseBlock(t, stderr, key)
}

func TestVerboseErrorOnlyAllowlistedHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Set in an order different from the allowlist, so display order is
		// proven to come from the allowlist.
		w.Header().Set("x-request-id", "v-request-id")
		w.Header().Set("apigw-requestid", "v-apigw-requestid")
		w.Header().Set("x-amzn-errortype", "v-errortype")
		w.Header().Set("x-amz-apigw-id", "v-apigw-id")
		w.Header().Set("x-amzn-requestid", "v-amzn-requestid")
		w.Header().Set("Set-Cookie", "session=must-not-print")
		w.Header().Set("x-revenium-backend", "internal-node-7")
		w.Header().Set("x-ratelimit-remaining", "41")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"boom"}`)
	}))
	defer srv.Close()

	var err error
	stderr := captureStderr(t, func() {
		c := NewClient(srv.URL, sentinelKey(), "", "", "", true)
		err = c.Do(context.Background(), http.MethodGet, "/x", nil, nil)
	})
	require.Error(t, err)

	var headerLines []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "< x-") || strings.HasPrefix(line, "< apigw-") {
			headerLines = append(headerLines, line)
		}
	}
	assert.Equal(t, []string{
		"< x-amzn-requestid: v-amzn-requestid",
		"< x-amz-apigw-id: v-apigw-id",
		"< x-amzn-errortype: v-errortype",
		"< apigw-requestid: v-apigw-requestid",
		"< x-request-id: v-request-id",
	}, headerLines)

	lower := strings.ToLower(stderr)
	for _, banned := range []string{"set-cookie", "session=", "x-revenium-backend", "internal-node-7", "x-ratelimit-remaining"} {
		assert.NotContains(t, lower, banned)
	}

	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, []apierrors.DiagnosticHeader{
		{Name: "x-amzn-requestid", Value: "v-amzn-requestid"},
		{Name: "x-amz-apigw-id", Value: "v-apigw-id"},
		{Name: "x-amzn-errortype", Value: "v-errortype"},
		{Name: "apigw-requestid", Value: "v-apigw-requestid"},
		{Name: "x-request-id", Value: "v-request-id"},
	}, apiErr.DiagnosticHeaders)
}

func TestVerboseErrorTruncatesLargeBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, strings.Repeat("a", 5120))
	}))
	defer srv.Close()

	var err error
	stderr := captureStderr(t, func() {
		c := NewClient(srv.URL, sentinelKey(), "", "", "", true)
		err = c.Do(context.Background(), http.MethodGet, "/x", nil, nil)
	})
	require.Error(t, err)
	assert.Contains(t, stderr, "(truncated, 5120 bytes)")
	assert.NotContains(t, stderr, strings.Repeat("a", apierrors.MaxVerboseBodyBytes+1))
}

func TestNonVerboseErrorOutputUnchanged(t *testing.T) {
	statuses := []struct {
		code    int
		body    string
		message string
		exit    int
	}{
		{http.StatusUnauthorized, `{"error":"unauthorized"}`, "Invalid API key. Run `revenium config set key <your-key>` to fix.", apierrors.ExitAuth},
		{http.StatusForbidden, `{"error":"forbidden"}`, "Access denied. Your API key may not have permission for this operation.", apierrors.ExitAuth},
		{http.StatusNotFound, `{"error":"not found"}`, "Resource not found.", apierrors.ExitNotFound},
		{http.StatusUnprocessableEntity, `{"message":"bad"}`, "Request failed (HTTP 422): bad", apierrors.ExitValidation},
		{http.StatusInternalServerError, `{"error":"internal"}`, cannedServerError, apierrors.ExitGeneral},
	}
	methods := []struct {
		name string
		call func(c *Client) error
	}{
		{"Do", func(c *Client) error {
			return c.Do(context.Background(), http.MethodGet, "/x", nil, nil)
		}},
		{"DoDownload", func(c *Client) error {
			_, err := c.DoDownload(context.Background(), "/x")
			return err
		}},
		{"DoUploadBinary", func(c *Client) error {
			return c.DoUploadBinary(context.Background(), "/x", "logo.png", []byte("png"), "image/png")
		}},
	}

	rows := 0
	for _, m := range methods {
		for _, s := range statuses {
			m, s := m, s
			rows++
			t.Run(fmt.Sprintf("%s/%d", m.name, s.code), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("x-amzn-requestid", "33333333-4444-5555-6666-777777777777")
					w.WriteHeader(s.code)
					fmt.Fprint(w, s.body)
				}))
				defer srv.Close()

				var err error
				stderr := captureStderr(t, func() {
					c := NewClient(srv.URL, sentinelKey(), "", "", "", false)
					err = m.call(c)
				})
				require.Error(t, err)
				assert.Equal(t, "", stderr)
				assert.Equal(t, s.message, err.Error())
				assert.Equal(t, s.exit, apierrors.ExitCodeFor(err))
			})
		}
	}
	assert.Equal(t, 15, rows)
}

func TestVerboseErrorIsRaceFree(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-amzn-requestid", "req-"+r.URL.Query().Get("n"))
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"boom"}`)
	}))
	defer srv.Close()

	const workers = 8
	errs := make([]error, workers)
	captureStderr(t, func() {
		c := NewClient(srv.URL, sentinelKey(), "", "", "", true)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, errs[i] = c.DoDownload(context.Background(), fmt.Sprintf("/x?n=%d", i))
			}(i)
		}
		wg.Wait()
	})

	for i, err := range errs {
		var apiErr *apierrors.APIError
		require.ErrorAs(t, err, &apiErr, "worker %d", i)
		require.NotEmpty(t, apiErr.DiagnosticHeaders, "worker %d", i)
		assert.Equal(t, fmt.Sprintf("req-%d", i), apiErr.DiagnosticHeaders[0].Value, "worker %d", i)
	}
}

// meteringSentinelKey is a metering key built at runtime. Its last four
// characters are WXYZ, so a test can prove neither the key nor its suffix is
// printed.
func meteringSentinelKey() string {
	return "rev_mk_" + strings.Repeat("M", 20) + "WXYZ"
}

const (
	canned403 = "Access denied. Your API key may not have permission for this operation."
	canned401 = "Invalid API key. Run `revenium config set key <your-key>` to fix."
	// wantMeteringKeyHint pins the hint text independently of the constant
	// in apierror.go, so a reworded constant fails here.
	wantMeteringKeyHint = "This is a metering key (rev_mk_ prefix). Metering keys can send usage data but cannot read data back. Reading needs a Revenium API key: run `revenium config set key` with one, or pass --api-key."
)

// forbiddenServer returns a stub that answers every request with a 403 and
// the gateway's ForbiddenException error type.
func forbiddenServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-amzn-errortype", "ForbiddenException")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestMeteringKey403ExplainsMeteringKey is DIAG-04 at the client level: a 403
// on a read made with a rev_mk_ key carries the fixed metering-key hint after
// the canned message, without -v, and never shows the key or its last four.
func TestMeteringKey403ExplainsMeteringKey(t *testing.T) {
	key := meteringSentinelKey()
	srv := forbiddenServer(t, `{"message":"Forbidden"}`)

	var err error
	stderr := captureStderr(t, func() {
		c := NewClient(srv.URL, key, "", "", "", false)
		err = c.Do(context.Background(), http.MethodGet, "/v2/api/sources", nil, nil)
	})

	require.Error(t, err)
	assert.Equal(t, canned403+"\n"+wantMeteringKeyHint, err.Error())
	assert.Contains(t, err.Error(), "metering key")
	assert.Contains(t, err.Error(), "cannot read data back")
	assert.Contains(t, err.Error(), "API key")
	assert.NotContains(t, err.Error(), key)
	assert.NotContains(t, err.Error(), "WXYZ")
	assert.Equal(t, apierrors.ExitAuth, apierrors.ExitCodeFor(err))
	assert.Equal(t, "", stderr, "the hint needs no -v, and without -v nothing reaches stderr")
}

// TestMeteringKey403NonMeteringKeyUnchanged pins that a 403 made with a key
// that is not a metering key keeps exactly the canned message.
func TestMeteringKey403NonMeteringKeyUnchanged(t *testing.T) {
	srv := forbiddenServer(t, `{"message":"Forbidden"}`)
	c := NewClient(srv.URL, sentinelKey(), "", "", "", false)

	err := c.Do(context.Background(), http.MethodGet, "/v2/api/sources", nil, nil)
	require.Error(t, err)
	assert.Equal(t, canned403, err.Error())
}

// TestMeteringKey401Unchanged pins that a 401 made with a metering key keeps
// exactly the canned 401 message: a 401 already says the key is invalid.
func TestMeteringKey401Unchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"message":"Unauthorized"}`)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL, meteringSentinelKey(), "", "", "", false)

	err := c.Do(context.Background(), http.MethodGet, "/v2/api/sources", nil, nil)
	require.Error(t, err)
	assert.Equal(t, canned401, err.Error())
}

// TestMeteringKey403OnMeterPathNoHint pins that a 403 on a metering send,
// where a metering key is the right key, keeps exactly the canned message.
// The second subtest builds the base URL the way `revenium meter` does.
func TestMeteringKey403OnMeterPathNoHint(t *testing.T) {
	cases := []struct {
		name   string
		client func(srvURL string) *Client
	}{
		{"meter base URL", func(srvURL string) *Client {
			return NewClient(srvURL+"/meter", meteringSentinelKey(), "", "", "", false)
		}},
		{"MeterBaseURL from profitstream", func(srvURL string) *Client {
			c := NewClient(srvURL+"/profitstream", meteringSentinelKey(), "", "", "", false)
			c.BaseURL = c.MeterBaseURL()
			return c
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu    sync.Mutex
				paths []string
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				w.Header().Set("x-amzn-errortype", "ForbiddenException")
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"message":"Forbidden"}`)
			}))
			t.Cleanup(srv.Close)

			c := tc.client(srv.URL)
			err := c.Do(context.Background(), http.MethodPost, "/v2/ai/completions", map[string]interface{}{}, nil)
			require.Error(t, err)
			assert.Equal(t, canned403, err.Error())

			mu.Lock()
			defer mu.Unlock()
			require.Len(t, paths, 1)
			assert.True(t, strings.HasPrefix(paths[0], "/meter/"), "path %q must start with /meter/", paths[0])
		})
	}
}

// TestMeteringKey403DownloadAndUpload pins that DoDownload and DoUploadBinary
// carry the hint too, because all three methods route through apiError.
func TestMeteringKey403DownloadAndUpload(t *testing.T) {
	srv := forbiddenServer(t, `{"message":"Forbidden"}`)
	c := NewClient(srv.URL, meteringSentinelKey(), "", "", "", false)

	_, err := c.DoDownload(context.Background(), "/v2/api/invoices/1/pdf")
	require.Error(t, err)
	assert.True(t, strings.HasSuffix(err.Error(), meteringKeyHint), "DoDownload: %q", err.Error())

	err = c.DoUploadBinary(context.Background(), "/v2/api/logo", "logo.png", []byte("png"), "image/png")
	require.Error(t, err)
	assert.True(t, strings.HasSuffix(err.Error(), meteringKeyHint), "DoUploadBinary: %q", err.Error())
}

// TestMeteringKey403VerboseNeverPrintsKey pins that under -v the full
// metering key never reaches stderr, even when the 403 body echoes it. The
// pre-existing `> x-api-key:` line keeps its **** plus last-4 mask.
func TestMeteringKey403VerboseNeverPrintsKey(t *testing.T) {
	key := meteringSentinelKey()
	srv := forbiddenServer(t, `{"message":"Forbidden","echo":"`+key+`"}`)

	var err error
	stderr := captureStderr(t, func() {
		c := NewClient(srv.URL, key, "", "", "", true)
		err = c.Do(context.Background(), http.MethodGet, "/v2/api/sources", nil, nil)
	})

	require.Error(t, err)
	assert.NotContains(t, stderr, key)
	assert.Contains(t, stderr, "****WXYZ")
	assert.Contains(t, stderr, "< x-amzn-errortype: ForbiddenException")
	assert.NotContains(t, bodyLine(stderr), key)
	assert.Contains(t, err.Error(), meteringKeyHint)
}

// TestMeteringKeyHintIsRaceFree runs 8 concurrent rev_mk_ 403s on one shared
// client. Each message carries the hint exactly once, and -race stays clean,
// because apiError writes only to its own APIError.
func TestMeteringKeyHintIsRaceFree(t *testing.T) {
	srv := forbiddenServer(t, `{"message":"Forbidden"}`)
	c := NewClient(srv.URL, meteringSentinelKey(), "", "", "", false)

	const workers = 8
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = c.Do(context.Background(), http.MethodGet, fmt.Sprintf("/v2/api/sources?n=%d", i), nil, nil)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		require.Error(t, err, "worker %d", i)
		assert.Equal(t, 1, strings.Count(err.Error(), meteringKeyHint), "worker %d: %q", i, err.Error())
	}
}
