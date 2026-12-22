package platform

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// clientMarker is planted in everything a client sends; no span and no
// metric may hold it.
const clientMarker = "client-marker-7f3a"

// telemetryRig is the middleware on providers of its own.
type telemetryRig struct {
	spans  *tracetest.InMemoryExporter
	reader *sdkmetric.ManualReader
	wrap   func(http.Handler) http.Handler
}

func newTelemetryRig(route string) telemetryRig {
	rig := telemetryRig{spans: tracetest.NewInMemoryExporter(), reader: sdkmetric.NewManualReader()}
	rig.wrap = httpTelemetry(func(*http.Request) string { return route },
		otelhttp.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(rig.spans))),
		otelhttp.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(rig.reader), sdkmetric.WithView(httpServerDurationView()))),
	)
	return rig
}

// span is the one span recorded.
func (r telemetryRig) span(t *testing.T) tracetest.SpanStub {
	t.Helper()
	spans := r.spans.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("%d spans, want one per request", len(spans))
	}
	return spans[0]
}

// durations is the request metric's data points.
func (r telemetryRig) durations(t *testing.T) []metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var out []metricdata.HistogramDataPoint[float64]
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != HTTPServerDurationMetric {
				t.Errorf("the library recorded %s: name it in internal/ops' libraryInstruments, or it is read by nothing", m.Name)
				continue
			}
			out = append(out, m.Data.(metricdata.Histogram[float64]).DataPoints...)
		}
	}
	return out
}

func keysOf(kvs []attribute.KeyValue) []string {
	var keys []string
	for _, kv := range kvs {
		keys = append(keys, string(kv.Key))
	}
	slices.Sort(keys)
	return keys
}

func attrOf(kvs []attribute.KeyValue, key string) string {
	for _, kv := range kvs {
		if string(kv.Key) == key {
			return kv.Value.String()
		}
	}
	return ""
}

// hostileRequest is a request that holds the marker wherever a client can
// put one.
func hostileRequest(method string) *http.Request {
	r := httptest.NewRequest(method, "/auth/identity-link/"+clientMarker+"?token="+clientMarker, strings.NewReader("body "+clientMarker))
	r.Host = clientMarker + ".example.test"
	r.RemoteAddr = "192.0.2.77:4321"
	for _, h := range []string{"User-Agent", "Authorization", "Cookie", "X-Forwarded-For", "Forwarded", "Referer", "X-Anything", "Tracestate", "Baggage"} {
		r.Header.Set(h, clientMarker)
	}
	r.Header.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	return r
}

// TestHTTPTelemetry_RecordsNothingTheClientSent: whatever a request holds,
// its span, its metric and the metric's exemplar carry the closed list of
// keys and never a value of the client's, the correlation id apart, which a
// client may choose (CorrelationIDMiddleware bounds it). The handler still
// gets the whole request, under the span that is exported.
func TestHTTPTelemetry_RecordsNothingTheClientSent(t *testing.T) {
	rig := newTelemetryRig("/auth/identity-link/{nonce}")
	var got *http.Request
	var body string
	h := CorrelationIDMiddleware(rig.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("X-Answer", clientMarker)
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, "answer "+clientMarker)
	})))
	req := hostileRequest(http.MethodPost)
	req.Header.Set(CorrelationIDHeader, "corr-123")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got == nil || got.URL.String() != req.URL.String() || got.Host != req.Host || got.RemoteAddr != req.RemoteAddr || got.Header.Get("Authorization") != clientMarker || got.Method != http.MethodPost {
		t.Fatalf("the handler got %+v, want the request as it came", got)
	}
	if body != "body "+clientMarker || rec.Code != http.StatusTeapot || !strings.Contains(rec.Body.String(), clientMarker) || rec.Header().Get("X-Answer") != clientMarker {
		t.Fatalf("body %q, answer %d %q, want both passed through whole", body, rec.Code, rec.Body.String())
	}

	span := rig.span(t)
	if in := trace.SpanContextFromContext(got.Context()); !in.IsValid() || !in.Equal(span.SpanContext) {
		t.Errorf("the handler ran under span %v, want the exported one, %v", in, span.SpanContext)
	}
	if span.Name != "POST /auth/identity-link/{nonce}" {
		t.Errorf("span name = %q, want the method and the route's pattern", span.Name)
	}
	if span.Parent.IsValid() {
		t.Errorf("the span has parent %v: a caller chose its trace", span.Parent)
	}
	allowed := []string{"correlation_id", "http.request.method", "http.response.body.size", "http.response.status_code", "http.route",
		"network.protocol.version", "server.address", "server.port", "url.scheme"}
	for _, kv := range span.Attributes {
		if !slices.Contains(allowed, string(kv.Key)) {
			t.Errorf("span attribute %s=%q: a new key, which must be checked before it is allowed", kv.Key, kv.Value.String())
		}
	}
	for key, want := range map[string]string{"correlation_id": "corr-123", "http.route": "/auth/identity-link/{nonce}", "http.request.method": "POST", "http.response.status_code": "418", "server.address": ""} {
		if v := attrOf(span.Attributes, key); v != want {
			t.Errorf("span %s = %q, want %q", key, v, want)
		}
	}
	points := rig.durations(t)
	if len(points) != 1 || points[0].Count != 1 {
		t.Fatalf("%d data points, want one request counted", len(points))
	}
	if keys := keysOf(points[0].Attributes.ToSlice()); !slices.Equal(keys, []string{"http.request.method", "http.response.status_code", "http.route"}) {
		t.Errorf("metric attributes = %v, want the method, the route and the status alone", keys)
	}
	// What the view drops leaves on the exemplar of a sampled request.
	if len(points[0].Exemplars) != 1 {
		t.Fatalf("%d exemplars, want the sampled request's", len(points[0].Exemplars))
	}
	dropped := points[0].Exemplars[0].FilteredAttributes
	for _, key := range keysOf(dropped) {
		if !slices.Contains([]string{"network.protocol.name", "network.protocol.version", "url.scheme"}, key) {
			t.Errorf("exemplar attribute %s: a new key, which must be checked before it is allowed", key)
		}
	}
	recorded := span.Name + span.Status.Description
	for _, kv := range slices.Concat(span.Attributes, points[0].Attributes.ToSlice(), dropped) {
		recorded += " " + string(kv.Key) + "=" + kv.Value.String()
	}
	for _, leak := range []string{clientMarker, "192.0.2.77", "4321", "0af7651916cd43dd8448eb211c80319c"} {
		if strings.Contains(recorded, leak) {
			t.Errorf("telemetry holds %q, which the client sent: %s", leak, recorded)
		}
	}
}

// TestHTTPTelemetry_ByOutcome: a request no route matched has no route, a
// method the client made up is OTHER, and a panic the middleware inside
// turns into a 500 is counted as one.
func TestHTTPTelemetry_ByOutcome(t *testing.T) {
	recoverer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if recover() != nil {
					w.WriteHeader(http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
	for _, tc := range []struct {
		name, method, route string
		handler             http.HandlerFunc
		wantSpan            string
		wantMethod          string
		wantStatus          string
	}{
		{"a panic", http.MethodGet, "/things/{id}", func(http.ResponseWriter, *http.Request) { panic(clientMarker) }, "GET /things/{id}", "GET", "500"},
		{"no route matched", http.MethodGet, "", http.NotFound, "GET", "GET", "404"},
		{"a method the client made up", "X" + clientMarker, "/things/{id}", http.NotFound, "HTTP /things/{id}", "_OTHER", "404"},
		{"an answer with no explicit status", http.MethodGet, "/things/{id}", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }, "GET /things/{id}", "GET", "200"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTelemetryRig(tc.route)
			rig.wrap(recoverer(tc.handler)).ServeHTTP(httptest.NewRecorder(), hostileRequest(tc.method))
			span := rig.span(t)
			if span.Name != tc.wantSpan {
				t.Errorf("span name = %q, want %q", span.Name, tc.wantSpan)
			}
			points := rig.durations(t)
			if len(points) != 1 {
				t.Fatalf("%d data points, want 1", len(points))
			}
			attrs := points[0].Attributes.ToSlice()
			if m, s, r := attrOf(attrs, "http.request.method"), attrOf(attrs, "http.response.status_code"), attrOf(attrs, "http.route"); m != tc.wantMethod || s != tc.wantStatus || r != tc.route {
				t.Errorf("metric = method %q status %q route %q, want %q %q %q", m, s, r, tc.wantMethod, tc.wantStatus, tc.route)
			}
			for _, kv := range slices.Concat(span.Attributes, attrs) {
				if strings.Contains(kv.Value.String(), clientMarker) {
					t.Errorf("%s = %q holds what the client sent", kv.Key, kv.Value.String())
				}
			}
		})
	}
}

// TestHTTPTelemetry_LeavesTheConnectionToTheHandler: a WebSocket upgrades,
// a stream flushes and a deadline is set through the wrapped writer.
func TestHTTPTelemetry_LeavesTheConnectionToTheHandler(t *testing.T) {
	rig := newTelemetryRig("/ws")
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte("hello"))
		_ = conn.Close(websocket.StatusNormalClosure, "")
	})
	mux.HandleFunc("/stream", func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Errorf("set a write deadline: %v", err)
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
	})
	srv := httptest.NewServer(rig.wrap(mux))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, srv.URL+"/ws", nil)
	if err != nil {
		t.Fatalf("dial through the middleware: %v", err)
	}
	if _, msg, err := conn.Read(ctx); err != nil || string(msg) != "hello" {
		t.Fatalf("read = %q, %v", msg, err)
	}
	_ = conn.CloseNow()
	resp, err := srv.Client().Get(srv.URL + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

// TestHTTPServerDurationView_DropsWhatALibraryAdds: an attribute a later
// version of the library records on the request metric adds it no series.
func TestHTTPServerDurationView_DropsWhatALibraryAdds(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithView(httpServerDurationView()))
	h, err := provider.Meter("a-library").Float64Histogram(HTTPServerDurationMetric)
	if err != nil {
		t.Fatal(err)
	}
	h.Record(context.Background(), 1, metric.WithAttributes(attribute.String("http.route", "/x"), attribute.String("client.address", clientMarker)))
	points := telemetryRig{reader: reader}.durations(t)
	if len(points) != 1 || !slices.Equal(keysOf(points[0].Attributes.ToSlice()), []string{"http.route"}) {
		t.Fatalf("data points = %+v, want http.route alone", points)
	}
}
