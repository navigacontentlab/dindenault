package dindenault

// DefaultCompressMinSize is the smallest body WithCompression gzips when it
// is given a size of zero or less. Below about a kilobyte gzip saves little,
// and base64 adds a third to the result.
const DefaultCompressMinSize = 1024

// WithCompression gzips responses for clients that send
// "Accept-Encoding: gzip", as Go and Node HTTP clients do by default. It
// applies to every registration: Connect, MCP and plain HTTP handlers.
//
// A response is compressed only when its body is at least minSize bytes
// (DefaultCompressMinSize when minSize <= 0), its Content-Type is text-like
// (text/*, JSON, JavaScript, XML, SVG), it has no Content-Encoding of its own
// and no "Cache-Control: no-transform", and gzip makes it smaller. A Connect
// handler that compresses with connect.WithCompressMinBytes sets
// Content-Encoding itself and is left alone; gRPC and binary protobuf
// responses are never touched.
//
// Lambda returns a gzipped body base64-encoded, which adds a third, but JSON
// usually shrinks five- to tenfold, so large responses come well under the
// 6 MB Lambda response limit. Leave it off when CloudFront or API Gateway in
// front of the function already compresses.
//
// Example:
//
//	app := dindenault.New(logger,
//	    dindenault.WithCompression(0),
//	    dindenault.WithMCP("/mcp", tools...),
//	)
func WithCompression(minSize int) Option {
	return func(a *App) {
		if minSize <= 0 {
			minSize = DefaultCompressMinSize
		}

		a.compressMinSize = minSize
	}
}
