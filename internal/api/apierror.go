package api

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/revenium/revenium-cli/internal/errors"
)

// diagnosticHeaderNames is the allowlist of response headers kept on an API
// error, in display order. It is an allowlist because the header map must
// never be dumped: it can carry Set-Cookie and internal headers.
// x-revenium-backend is excluded because its meaning is unknown.
var diagnosticHeaderNames = []string{
	"x-amzn-requestid",
	"x-amz-apigw-id",
	"x-amzn-errortype",
	"apigw-requestid",
	"x-request-id",
}

// meteringKeyPrefix is the prefix Revenium gives metering keys.
const meteringKeyPrefix = "rev_mk_"

// meteringKeyHint is appended to a 403 on a read made with a metering key.
// It is a fixed string: nothing is ever interpolated into it, not the key,
// not its length and not any part of it.
const meteringKeyHint = "This is a metering key (rev_mk_ prefix). Metering keys can send usage data but cannot read data back. Reading needs a Revenium API key: run `revenium config set key` with one, or pass --api-key."

// isMeterRequest reports whether resp answered a request to the metering API,
// whose base path is /meter (see MeterBaseURL). A metering key is the right
// key there, so the metering-key hint must not fire.
func isMeterRequest(resp *http.Response) bool {
	return resp.Request != nil && resp.Request.URL != nil &&
		strings.Contains(resp.Request.URL.Path, "/meter/")
}

// apiError is the single error decorator for Do, DoDownload and
// DoUploadBinary. It maps the response to an *errors.APIError, attaches the
// allowlisted diagnostic headers, and under -v writes the sanitised
// diagnostic block to stderr in one write. It lives outside client.go so
// client.go keeps the line numbers the drift report cites, and it mutates no
// *Client field, so concurrent calls on a shared client stay race-free.
func (c *Client) apiError(resp *http.Response) error {
	err := mapHTTPError(resp)
	apiErr, ok := err.(*errors.APIError)
	if !ok {
		return err
	}
	for _, name := range diagnosticHeaderNames {
		if v := resp.Header.Get(name); v != "" {
			apiErr.DiagnosticHeaders = append(apiErr.DiagnosticHeaders, errors.DiagnosticHeader{
				Name:  name,
				Value: errors.SanitizeHeaderValue(v),
			})
		}
	}
	// DIAG-04: a 403 made with a metering key gets the fixed metering-key
	// hint, so an operator can tell a key-type problem from a permission
	// problem. It is 403 only, because a 401 already says the key is
	// invalid. It is skipped on /meter/ sends, where a metering key is the
	// right key and the refusal is something else; telling the operator to
	// swap keys there would misdirect them. The hint is a constant and never
	// interpolates the key. It applies without -v, because DIAG-04 is its own
	// requirement, and it writes only to this call's own APIError.
	if resp.StatusCode == http.StatusForbidden &&
		strings.HasPrefix(c.APIKey, meteringKeyPrefix) &&
		!isMeterRequest(resp) {
		apiErr.Message += "\n" + meteringKeyHint
	}
	if c.Verbose {
		fmt.Fprint(os.Stderr, apiErr.VerboseError(c.APIKey))
	}
	return apiErr
}
