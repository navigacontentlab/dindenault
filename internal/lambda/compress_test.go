package lambda_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/navigacontentlab/dindenault/internal/lambda"
)

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"":                      false,
		"gzip":                  true,
		"GZIP":                  true,
		"gzip, deflate, br":     true,
		"br;q=1.0, gzip;q=0.8":  true,
		"x-gzip":                true,
		"gzip;q=0":              false,
		"gzip; q=0.0":           false,
		"*":                     true,
		"*;q=0":                 false,
		"*, gzip;q=0":           false,
		"identity":              false,
		"deflate, br":           false,
		"gzip;q=0.001, br;q=1":  true,
		"identity;q=1, *;q=0.5": true,
	} {
		if got := lambda.AcceptsGzip(header); got != want {
			t.Errorf("AcceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}

// write fills a writer as a handler would and returns it.
func write(t *testing.T, contentType, body string, headers map[string]string) *lambda.ProxyResponseWriter {
	t.Helper()

	w := lambda.NewProxyResponseWriter()
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}

	for k, v := range headers {
		w.Header().Set(k, v)
	}

	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}

	return w
}

func gunzip(t *testing.T, resp lambda.Response) string {
	t.Helper()

	if !resp.IsBase64Encoded {
		t.Fatal("gzipped body is not base64-encoded")
	}

	raw, err := base64.StdEncoding.DecodeString(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}

	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}

	return string(out)
}

func TestGzipCompressesLargeJSON(t *testing.T) {
	body := `{"items":[` + strings.Repeat(`{"title":"hello world"},`, 200) + `{}]}`
	w := write(t, "application/json", body, map[string]string{
		"Content-Length": "123",
		"ETag":           `"abc"`,
	})

	if err := w.Gzip(1024, true); err != nil {
		t.Fatal(err)
	}

	resp, err := w.GetLambdaResponse()
	if err != nil {
		t.Fatal(err)
	}

	if got := gunzip(t, resp); got != body {
		t.Errorf("body after gunzip differs: %d bytes, want %d", len(got), len(body))
	}

	for key, want := range map[string]string{
		"Content-Encoding": "gzip",
		"Vary":             "Accept-Encoding",
		"Etag":             `W/"abc"`,
		"Content-Length":   "",
	} {
		if got := http.Header(resp.MultiValueHeaders).Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}

	if resp.Headers["Content-Encoding"] != "gzip" {
		t.Error("Content-Encoding missing from the single-value headers")
	}
}

func TestGzipLeavesResponseAlone(t *testing.T) {
	large := strings.Repeat("a", 4096)

	for name, tc := range map[string]struct {
		contentType string
		body        string
		headers     map[string]string
		accepts     bool
		wantVary    bool
	}{
		"client does not accept gzip": {"application/json", large, nil, false, true},
		"too small":                   {"application/json", "{}", nil, true, false},
		"binary protobuf":             {"application/proto", large, nil, true, false},
		"grpc":                        {"application/grpc+proto", large, nil, true, false},
		"grpc-web json":               {"application/grpc-web+json", large, nil, true, false},
		"connect streaming":           {"application/connect+json", large, nil, true, false},
		"image":                       {"image/png", large, nil, true, false},
		"already encoded":             {"application/json", large, map[string]string{"Content-Encoding": "gzip"}, true, false},
		"no-transform":                {"text/html", large, map[string]string{"Cache-Control": "public, No-Transform"}, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := write(t, tc.contentType, tc.body, tc.headers)

			if err := w.Gzip(1024, tc.accepts); err != nil {
				t.Fatal(err)
			}

			resp, err := w.GetLambdaResponse()
			if err != nil {
				t.Fatal(err)
			}

			h := http.Header(resp.MultiValueHeaders)
			if h.Get("Content-Encoding") == "gzip" && tc.headers["Content-Encoding"] == "" {
				t.Error("response was gzipped")
			}

			if resp.Body != tc.body {
				t.Error("body changed")
			}

			if got := h.Get("Vary") != ""; got != tc.wantVary {
				t.Errorf("Vary set = %v, want %v", got, tc.wantVary)
			}
		})
	}
}

func TestGzipKeepsSmallerOriginal(t *testing.T) {
	// The gzip header and trailer alone are larger than two bytes.
	w := write(t, "text/plain", "ab", nil)

	if err := w.Gzip(1, true); err != nil {
		t.Fatal(err)
	}

	resp, err := w.GetLambdaResponse()
	if err != nil {
		t.Fatal(err)
	}

	if got := http.Header(resp.MultiValueHeaders).Get("Content-Encoding"); got != "" {
		t.Errorf("Content-Encoding = %q, want none", got)
	}

	if resp.Body != "ab" || resp.IsBase64Encoded {
		t.Errorf("body = %q (base64 %v), want the original", resp.Body, resp.IsBase64Encoded)
	}
}

func TestGzipMergesVary(t *testing.T) {
	w := write(t, "text/html", strings.Repeat("x", 2048), map[string]string{"Vary": "Origin"})

	if err := w.Gzip(1024, true); err != nil {
		t.Fatal(err)
	}

	resp, err := w.GetLambdaResponse()
	if err != nil {
		t.Fatal(err)
	}

	if got := resp.Headers["Vary"]; got != "Origin, Accept-Encoding" {
		t.Errorf("Vary = %q, want %q", got, "Origin, Accept-Encoding")
	}
}
