package platform

import (
	"io"
	"net/http"
)

// MaxBytesReader is http.MaxBytesReader for a request served behind
// middleware, and what every handler limits a body with (a test keeps
// http.MaxBytesReader itself out of them).
//
// Past the limit, net/http tells its own ResponseWriter that the rest of
// the body will not be read, so the answer leaves at once and the
// connection closes. It finds that writer by its type alone: handed one a
// middleware wrapped, as every handler is since HTTPTelemetry, it tells
// nobody, and the answer waits for the rest of a body the client may never
// send. So the writer is unwrapped first, the way http.ResponseController
// unwraps one.
func MaxBytesReader(w http.ResponseWriter, body io.ReadCloser, limit int64) io.ReadCloser {
	for {
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return http.MaxBytesReader(w, body, limit)
		}
		w = wrapped.Unwrap()
	}
}
