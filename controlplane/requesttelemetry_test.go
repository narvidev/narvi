package controlplane

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// requestsServed is how many requests the request metric counted, by
// method, route and status.
func requestsServed(t *testing.T) map[string]uint64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := metrictest.Reader().Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	served := map[string]uint64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != platform.HTTPServerDurationMetric {
				continue
			}
			for _, dp := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				value := func(key string) string {
					for _, kv := range dp.Attributes.ToSlice() {
						if string(kv.Key) == key {
							return kv.Value.String()
						}
					}
					return "none"
				}
				served[value("http.request.method")+" "+value("http.route")+" "+value("http.response.status_code")] += dp.Count
			}
		}
	}
	return served
}

// TestRequestMiddleware_CountsEveryRequestByItsRoute: each request is
// counted once under the pattern of the route that served it, nested or
// not, never its path; a panic as the 500 it answers; a request its
// group's own gate refused, before any route was chosen, under the group's
// pattern; and one no route matched under none.
func TestRequestMiddleware_CountsEveryRequestByItsRoute(t *testing.T) {
	metrictest.Reader()
	router := chi.NewRouter()
	useRequestMiddleware(router)
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	router.Get("/health", ok)
	router.Route("/api/things", func(r chi.Router) {
		r.Get("/{thingID}", ok)
		r.With(func(next http.Handler) http.Handler { return next }).Post("/{thingID}/parts/{partID}", ok)
		r.Get("/{thingID}/broken", func(http.ResponseWriter, *http.Request) { panic("broken") })
		r.With(func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
		}).Get("/{thingID}/private", ok)
	})
	router.Route("/api/gated", func(r chi.Router) {
		r.Use(func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
		})
		r.Get("/{thingID}", ok)
	})
	for _, tc := range []struct{ method, path, want string }{
		{"GET", "/health", "GET /health 204"},
		{"GET", "/api/things/7f3a", "GET /api/things/{thingID} 204"},
		{"POST", "/api/things/7f3a/parts/9", "POST /api/things/{thingID}/parts/{partID} 204"},
		{"GET", "/api/things/7f3a/broken", "GET /api/things/{thingID}/broken 500"},
		{"GET", "/api/things/7f3a/private", "GET /api/things/{thingID}/private 401"},
		{"GET", "/api/gated/7f3a", "GET /api/gated/* 401"},
		{"GET", "/nowhere/7f3a", "GET none 404"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			before := requestsServed(t)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			moved := map[string]uint64{}
			for k, n := range requestsServed(t) {
				if n != before[k] {
					moved[k] = n - before[k]
				}
			}
			if len(moved) != 1 || moved[tc.want] != 1 {
				t.Errorf("counted %v, want one request under %q", moved, tc.want)
			}
			if rec.Header().Get(platform.CorrelationIDHeader) == "" {
				t.Error("the answer carries no correlation id")
			}
		})
	}
}

// TestRequestMiddleware_TheSpanCarriesTheCorrelationID: a request's span
// carries the id its answer and its log lines do, minted or sent.
func TestRequestMiddleware_TheSpanCarriesTheCorrelationID(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	router := chi.NewRouter()
	useRequestMiddleware(router)
	router.Get("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))

	got := spans.GetSpans()
	if len(got) != 1 || got[0].Name != "GET /health" {
		t.Fatalf("spans = %+v, want one, GET /health", got)
	}
	carried := ""
	for _, kv := range got[0].Attributes {
		if kv.Key == "correlation_id" {
			carried = kv.Value.AsString()
		}
	}
	if want := rec.Header().Get(platform.CorrelationIDHeader); want == "" || carried != want {
		t.Errorf("the span carries correlation_id %q, want the answer's %q", carried, want)
	}
}

// TestGitHubAppClientCountsErrors: the App client passes no shadow gate, so
// its own transport is the one that counts the code host's errors, and every
// App client the composition root builds is built on it.
func TestGitHubAppClientCountsErrors(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "serve.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	built := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || types.ExprString(call.Fun) != "githubapp.New" {
			return true
		}
		built++
		if client := types.ExprString(call.Args[0]); client != "githubAppHTTPClient" {
			t.Errorf("githubapp.New is given %s, want githubAppHTTPClient: its requests would go uncounted", client)
		}
		return true
	})
	// The boot check's and the one the control plane runs on.
	if built < 2 {
		t.Fatalf("found %d App clients in serve.go, want at least 2: the scan no longer sees them", built)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	metrictest.Moved(t, "github_api_errors_total", metrictest.Attrs{"op": "get_app", "class": "server_error"}, func() {
		resp, err := githubAppHTTPClient.Get(srv.URL + "/app")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	})
}
