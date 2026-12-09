package dindenault_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/navigacontentlab/dindenault"
)

var largeJSON = `{"items":[` + strings.Repeat(`{"title":"hello world"},`, 200) + `{}]}`

func jsonHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, largeJSON)
	})
}

func decodeGzip(t *testing.T, body string) string {
	t.Helper()

	raw, err := base64.StdEncoding.DecodeString(body)
	require.NoError(t, err)

	zr, err := gzip.NewReader(bytes.NewReader(raw))
	require.NoError(t, err)

	out, err := io.ReadAll(zr)
	require.NoError(t, err)

	return string(out)
}

func TestWithCompressionALB(t *testing.T) {
	app := dindenault.New(slog.Default(),
		dindenault.WithCompression(0),
		dindenault.WithPlainService("/", jsonHandler()),
	)

	resp, err := app.Handle()(t.Context(), events.ALBTargetGroupRequest{
		HTTPMethod: http.MethodGet,
		Path:       "/mcp",
		Headers:    map[string]string{"accept-encoding": "gzip, deflate"},
	})
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.True(t, resp.IsBase64Encoded)
	assert.Equal(t, "gzip", resp.Headers["Content-Encoding"])
	assert.Equal(t, "Accept-Encoding", resp.Headers["Vary"])
	assert.Less(t, len(resp.Body), len(largeJSON))
	assert.Equal(t, largeJSON, decodeGzip(t, resp.Body))
}

func TestWithCompressionAPIGateway(t *testing.T) {
	app := dindenault.New(slog.Default(),
		dindenault.WithCompression(0),
		dindenault.WithPlainService("/", jsonHandler()),
	)

	resp, err := app.HandleAPIGateway()(t.Context(), events.APIGatewayV2HTTPRequest{
		Version: "2.0",
		RawPath: "/mcp",
		Headers: map[string]string{"accept-encoding": "gzip"},
		RequestContext: events.APIGatewayV2HTTPRequestContext{
			HTTP: events.APIGatewayV2HTTPRequestContextHTTPDescription{Method: http.MethodPost, Path: "/mcp"},
		},
	})
	require.NoError(t, err)

	assert.Equal(t, "gzip", resp.Headers["Content-Encoding"])
	assert.Equal(t, largeJSON, decodeGzip(t, resp.Body))
}

func TestCompressionOffByDefault(t *testing.T) {
	app := dindenault.New(slog.Default(),
		dindenault.WithPlainService("/", jsonHandler()),
	)

	resp, err := app.Handle()(t.Context(), events.ALBTargetGroupRequest{
		HTTPMethod: http.MethodGet,
		Path:       "/",
		Headers:    map[string]string{"accept-encoding": "gzip"},
	})
	require.NoError(t, err)

	assert.Empty(t, resp.Headers["Content-Encoding"])
	assert.False(t, resp.IsBase64Encoded)
	assert.Equal(t, largeJSON, resp.Body)
}

func TestWithCompressionClientWithoutGzip(t *testing.T) {
	app := dindenault.New(slog.Default(),
		dindenault.WithCompression(0),
		dindenault.WithPlainService("/", jsonHandler()),
	)

	resp, err := app.Handle()(t.Context(), events.ALBTargetGroupRequest{
		HTTPMethod: http.MethodGet,
		Path:       "/",
	})
	require.NoError(t, err)

	assert.Empty(t, resp.Headers["Content-Encoding"])
	assert.Equal(t, "Accept-Encoding", resp.Headers["Vary"])
	assert.Equal(t, largeJSON, resp.Body)
}
