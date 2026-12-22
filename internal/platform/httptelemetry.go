package platform

// This file serves every route through otelhttp (technical plan §51.4): one
// server span and one duration point per request, by the route's pattern.
//
// otelhttp describes a request with what the client sent: the raw path and
// query, the Host, the User-Agent, the client's address, an unknown method
// as typed. None of it may reach a span or a metric here (§51.7): a path
// holds unbounded ids and, on /auth/identity-link/{nonce}, a credential. So
// otelhttp is never shown the request. It is given an empty one, carrying
// the method and the protocol alone, and the handler behind it is given
// the real one, its body untouched. A key otelhttp starts to record in a
// later version then has nothing of the client's to read. That, not the
// view below, is what keeps the client's data out: what a view drops from a
// series still leaves on that series' exemplars.

import (
	"context"
	"net/http"
	"net/url"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/trace"
)

// HTTPServerDurationMetric is the instrument otelhttp records each request
// on, in seconds, by method, route pattern and status code.
const HTTPServerDurationMetric = "http.server.request.duration"

const (
	attrHTTPMethod     = attribute.Key("http.request.method")
	attrHTTPRoute      = attribute.Key("http.route")
	attrHTTPStatusCode = attribute.Key("http.response.status_code")
	// attrCorrelationID is the log lines' own key (§5.3), so a span joins
	// them by one name.
	attrCorrelationID = attribute.Key("correlation_id")
)

// observedMethods are the methods named on a span and on the metric; any
// other is unknownMethod, never what the client typed.
var observedMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPost: true, http.MethodPut: true, http.MethodPatch: true,
	http.MethodDelete: true, http.MethodConnect: true, http.MethodOptions: true, http.MethodTrace: true,
}

const unknownMethod = "OTHER"

// MaxRoutePatterns is how many route patterns the request metric has room
// for, about twice what the router has. A route group's own pattern counts,
// and so do a composed module's. A test in controlplane fails when the
// router has more.
const MaxRoutePatterns = 512

// requestSeriesLimit is how many series the request metric may hold: every
// method observed, on every pattern and on no route at all, with every
// status there is. Each of the three is a closed list, so no request can
// add a series past it, and a series costs nothing until a request makes
// it. The SDK's own limit, 2000 an instrument, is one this control plane
// comes near: past it a new route and status is folded into one unnamed
// series, and an outage's 500s, the last to appear, would be the ones
// folded.
func requestSeriesLimit() int {
	statuses := 0
	for code := 100; code < 600; code++ {
		if http.StatusText(code) != "" {
			statuses++
		}
	}
	return (MaxRoutePatterns + 1) * (len(observedMethods) + 1) * statuses
}

// cardinalityLimit gives histograms requestSeriesLimit and leaves every
// other kind the SDK's own. The SDK sets a limit by kind of instrument, not
// by instrument; the attributes of the others are closed lists too (§51.7).
func cardinalityLimit(kind sdkmetric.InstrumentKind) (limit int, fallback bool) {
	if kind == sdkmetric.InstrumentKindHistogram {
		return requestSeriesLimit(), false
	}
	return 0, true
}

// servedRequestKey is the context key the real request travels under, past
// otelhttp.
type servedRequestKey struct{}

// HTTPTelemetry returns the middleware that counts and traces each request.
// route returns the pattern of the route that served a request, "" for
// none, and is read once the handler has returned. It is mounted after
// CorrelationIDMiddleware, whose id the span carries, and before the
// middleware that turns a panic into a 500, which it must see to count.
//
// A traceparent header is not read: a caller does not choose the trace its
// request belongs to.
func HTTPTelemetry(route func(*http.Request) string) func(http.Handler) http.Handler {
	return httpTelemetry(route)
}

func httpTelemetry(route func(*http.Request) string, opts ...otelhttp.Option) func(http.Handler) http.Handler {
	instrument := otelhttp.NewMiddleware("", opts...)
	return func(next http.Handler) http.Handler {
		instrumented := instrument(http.HandlerFunc(func(w http.ResponseWriter, observed *http.Request) {
			ctx := observed.Context()
			served := ctx.Value(servedRequestKey{}).(*http.Request).WithContext(ctx)
			span := trace.SpanFromContext(ctx)
			if id, ok := CorrelationIDFromContext(ctx); ok {
				span.SetAttributes(attrCorrelationID.String(id))
			}
			next.ServeHTTP(w, served)
			// otelhttp names the span and labels the metric after the
			// pattern it finds here once this handler returns.
			if pattern := route(served); pattern != "" {
				observed.Pattern = pattern
				span.SetAttributes(attrHTTPRoute.String(pattern))
			}
		}))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method := r.Method
			if !observedMethods[method] {
				method = unknownMethod
			}
			observed := &http.Request{
				Method: method, Proto: r.Proto, ProtoMajor: r.ProtoMajor, ProtoMinor: r.ProtoMinor,
				URL: &url.URL{}, Header: http.Header{}, Body: http.NoBody,
			}
			instrumented.ServeHTTP(w, observed.WithContext(context.WithValue(r.Context(), servedRequestKey{}, r)))
		})
	}
}

// httpServerDurationView keeps the request metric's series to the three
// attributes §51.4 names, whatever else otelhttp records. The SDK hands
// what it drops to an exemplar, one sampled request kept beside a series
// with its trace id: today the scheme and the protocol of the empty request
// otelhttp is shown.
func httpServerDurationView() sdkmetric.View {
	return sdkmetric.NewView(
		sdkmetric.Instrument{Name: HTTPServerDurationMetric},
		sdkmetric.Stream{AttributeFilter: attribute.NewAllowKeysFilter(attrHTTPMethod, attrHTTPRoute, attrHTTPStatusCode)},
	)
}
