package lambda

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// Gzip compresses the buffered body when the response is worth it: at least
// minSize bytes, a text-like Content-Type, no Content-Encoding of its own and
// no "Cache-Control: no-transform". It sets "Vary: Accept-Encoding" on every
// such response, so caches keep the two forms apart, but compresses only when
// acceptsGzip is true and the result is smaller. A strong ETag becomes weak,
// since the bytes no longer match it.
//
// Call it after the handler has written and before GetLambdaResponse. The
// gzipped body is not UTF-8, so GetLambdaResponse sends it base64-encoded.
func (r *ProxyResponseWriter) Gzip(minSize int, acceptsGzip bool) error {
	if !r.compressible(minSize) {
		return nil
	}

	r.addVary()

	if !acceptsGzip {
		return nil
	}

	var buf bytes.Buffer

	// gzip.NewWriterLevel only fails on an invalid level.
	zw, _ := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)

	if _, err := zw.Write(r.body.Bytes()); err != nil {
		return fmt.Errorf("gzip response body: %w", err)
	}

	if err := zw.Close(); err != nil {
		return fmt.Errorf("gzip response body: %w", err)
	}

	if buf.Len() >= r.body.Len() {
		return nil
	}

	r.body = buf
	r.headers.Set("Content-Encoding", "gzip")
	r.headers.Del("Content-Length")

	if etag := r.headers.Get("ETag"); strings.HasPrefix(etag, `"`) {
		r.headers.Set("ETag", "W/"+etag)
	}

	return nil
}

// addVary adds Accept-Encoding to Vary, in the one header value so the
// single-value Headers map still carries it.
func (r *ProxyResponseWriter) addVary() {
	vary := r.headers.Values("Vary")
	for _, v := range vary {
		for field := range strings.SplitSeq(v, ",") {
			if f := strings.TrimSpace(field); f == "*" || strings.EqualFold(f, "Accept-Encoding") {
				return
			}
		}
	}

	r.headers.Set("Vary", strings.Join(append(vary, "Accept-Encoding"), ", "))
}

// compressible reports whether the response may be gzipped.
func (r *ProxyResponseWriter) compressible(minSize int) bool {
	switch {
	case r.status < http.StatusOK,
		r.status == http.StatusNoContent,
		r.status == http.StatusNotModified,
		r.body.Len() < minSize,
		r.headers.Get("Content-Encoding") != "",
		strings.Contains(strings.ToLower(r.headers.Get("Cache-Control")), "no-transform"):
		return false
	}

	return compressibleType(r.headers.Get(contentTypeHeaderKey))
}

// compressibleType reports whether a Content-Type is text that gzip shrinks.
// Binary formats are left out: images and archives are compressed already,
// and gRPC and Connect streaming frame and compress their messages
// themselves, so an HTTP Content-Encoding would break them.
func compressibleType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}

	// application/connect+json and application/grpc-web+json are framed
	// streams, not JSON documents.
	if strings.HasPrefix(mediaType, "application/connect+") ||
		strings.HasPrefix(mediaType, "application/grpc") {
		return false
	}

	if strings.HasPrefix(mediaType, "text/") ||
		strings.HasSuffix(mediaType, "+json") ||
		strings.HasSuffix(mediaType, "+xml") {
		return true
	}

	switch mediaType {
	case "application/json",
		"application/javascript",
		"application/xml",
		"application/x-ndjson",
		"application/manifest+json",
		"image/svg+xml":
		return true
	}

	return false
}

// AcceptsGzip reports whether an Accept-Encoding header allows gzip: gzip or
// "*" listed with a q-value above zero. An explicit "gzip;q=0" refuses it
// even when "*" is accepted.
func AcceptsGzip(acceptEncoding string) bool {
	wildcard := false

	for part := range strings.SplitSeq(acceptEncoding, ",") {
		name, params, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))

		q := 1.0

		for param := range strings.SplitSeq(params, ";") {
			key, value, ok := strings.Cut(param, "=")
			if ok && strings.EqualFold(strings.TrimSpace(key), "q") {
				if v, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
					q = v
				}
			}
		}

		switch name {
		case "gzip", "x-gzip":
			return q > 0
		case "*":
			wildcard = q > 0
		}
	}

	return wildcard
}
