//go:build integration

package controlplane

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sync/errgroup"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/ops"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// postgresRelay stands between a pool and its Postgres, and can be cut: the
// connections it carries drop and new ones are refused, as when the
// database goes away.
type postgresRelay struct {
	listener net.Listener
	mu       sync.Mutex
	open     []net.Conn
	group    errgroup.Group
}

// relayTo starts a relay to the Postgres connStr names and returns it with
// the connection string that goes through it.
func relayTo(t *testing.T, connStr string) (*postgresRelay, string) {
	t.Helper()
	target, err := url.Parse(connStr)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &postgresRelay{listener: listener}
	postgres := target.Host
	r.group.Go(func() error {
		for {
			client, err := listener.Accept()
			if err != nil {
				return nil
			}
			server, err := net.Dial("tcp", postgres)
			if err != nil {
				_ = client.Close()
				continue
			}
			r.mu.Lock()
			r.open = append(r.open, client, server)
			r.mu.Unlock()
			for from, to := range map[net.Conn]net.Conn{client: server, server: client} {
				r.group.Go(func() error {
					_, _ = io.Copy(to, from)
					_ = to.Close()
					return nil
				})
			}
		}
	})
	t.Cleanup(r.cut)
	target.Host = listener.Addr().String()
	return r, target.String()
}

// cut drops every connection and refuses new ones, and returns once none is
// left.
func (r *postgresRelay) cut() {
	_ = r.listener.Close()
	r.mu.Lock()
	for _, conn := range r.open {
		_ = conn.Close()
	}
	r.mu.Unlock()
	_ = r.group.Wait()
}

// serverErrorAlert is APIServerErrorShareHigh's condition, as shipped, read
// from requestsServed's counts.
type serverErrorAlert struct {
	failed, all [][3]string
	share       float64
	minimum     uint64
}

func loadServerErrorAlert(t *testing.T) serverErrorAlert {
	t.Helper()
	alerts, err := ops.LoadAlerts("../deploy/observability/alerts")
	if err != nil {
		t.Fatal(err)
	}
	shape := regexp.MustCompile(`^ratio\(sum\(count\(http\.server\.request\.duration\{(.*?)\}\)\), sum\(count\(http\.server\.request\.duration\{(.*?)\}\)\)\) > ([0-9.]+) over 10m, minimum (\d+) requests in the window$`)
	for _, alert := range alerts {
		if alert.Name != "APIServerErrorShareHigh" {
			continue
		}
		parts := shape.FindStringSubmatch(alert.Condition)
		if parts == nil {
			t.Fatalf("the condition changed shape, and this test no longer reads it: %s", alert.Condition)
		}
		var out serverErrorAlert
		out.failed, out.all = matchers(t, parts[1]), matchers(t, parts[2])
		if out.share, err = strconv.ParseFloat(parts[3], 64); err != nil {
			t.Fatal(err)
		}
		if out.minimum, err = strconv.ParseUint(parts[4], 10, 64); err != nil {
			t.Fatal(err)
		}
		return out
	}
	t.Fatal("no alert APIServerErrorShareHigh")
	return serverErrorAlert{}
}

// matchers splits a selector's body into label, operator and value.
func matchers(t *testing.T, selector string) [][3]string {
	t.Helper()
	var out [][3]string
	for _, term := range strings.Split(selector, ", ") {
		m := regexp.MustCompile(`^([a-z_.]+)(=~|!=|=)"(.*)"$`).FindStringSubmatch(term)
		if m == nil {
			t.Fatalf("selector term %q is not one this test reads", term)
		}
		out = append(out, [3]string{m[1], m[2], m[3]})
	}
	return out
}

// selected counts the requests of served, keyed as requestsServed keys them,
// that every matcher selects.
func selected(served map[string]uint64, matchers [][3]string) uint64 {
	var total uint64
	for key, n := range served {
		fields := strings.Fields(key)
		labels := map[string]string{"http.request.method": fields[0], "http.route": fields[1], "http.response.status_code": fields[2]}
		keep := true
		for _, m := range matchers {
			value, operand := labels[m[0]], m[2]
			switch m[1] {
			case "=~":
				keep = keep && regexp.MustCompile(`^(?:`+operand+`)$`).MatchString(value)
			case "!=":
				keep = keep && value != operand
			default:
				keep = keep && value == operand
			}
		}
		if keep {
			total += n
		}
	}
	return total
}

func (a serverErrorAlert) fires(served map[string]uint64) bool {
	all := selected(served, a.all)
	return all >= a.minimum && float64(selected(served, a.failed)) > a.share*float64(all)
}

// TestBuild_ADatabaseOutageIsServerErrors: on the production router, once
// Postgres is gone, a signed-in person is answered by server errors, never
// told they are signed out, and the shipped alert on the share of server
// errors fires; it does not while the same person is served. Without a
// cookie, a request is refused as ever.
func TestBuild_ADatabaseOutageIsServerErrors(t *testing.T) {
	metrictest.Reader() // before Build, whose router takes the provider then global
	setRequiredEnv(t)
	direct, connStr := newTestPool(t)
	cookie := createMaintainerSession(context.Background(), t, direct)

	relay, relayed := relayTo(t, connStr)
	t.Setenv("NARVI_DATABASE_URL", relayed)
	cfg, err := platform.Load()
	if err != nil {
		t.Fatalf("platform.Load: %v", err)
	}
	pool, err := narvipg.NewPool(context.Background(), relayed)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)
	app, err := Build(context.Background(), cfg, pool)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	alert := loadServerErrorAlert(t)
	// since is what was counted after before.
	since := func(before map[string]uint64) map[string]uint64 {
		moved := map[string]uint64{}
		for k, n := range requestsServed(t) {
			if n > before[k] {
				moved[k] = n - before[k]
			}
		}
		return moved
	}

	before := requestsServed(t)
	for range 2 * alert.minimum {
		if rec := serveRouter(app.Router, http.MethodGet, "/api/me", cookie); rec.Code != http.StatusOK {
			t.Fatalf("GET /api/me with the database up: %d %s", rec.Code, rec.Body)
		}
	}
	if served := since(before); alert.fires(served) {
		t.Fatalf("the alert fires on a healthy control plane: %v", served)
	}

	relay.cut()

	before = requestsServed(t)
	const id = "11111111-1111-1111-1111-111111111111"
	param := regexp.MustCompile(`\{[^}]+\}`)
	asked := 0
	for _, route := range app.Routes() {
		path, ok := strings.CutPrefix(route, "GET ")
		if !ok || !strings.HasPrefix(path, "/api/") {
			continue
		}
		asked++
		// The gate reads the session before any route runs, so no route
		// here is reached.
		if rec := serveRouter(app.Router, http.MethodGet, param.ReplaceAllString(path, id), cookie); rec.Code != http.StatusInternalServerError {
			t.Errorf("%s with the database gone: %d, want 500", route, rec.Code)
		}
	}
	if asked < 50 {
		t.Fatalf("asked %d /api routes, want at least 50: the walk no longer sees them", asked)
	}
	// Outside /api, what reads the same session and the browser's socket.
	for _, path := range []string{"/auth/identity-link/a-nonce", "/sessions/" + id + "/ws?type=client"} {
		if rec := serveRouter(app.Router, http.MethodGet, path, cookie); rec.Code != http.StatusInternalServerError {
			t.Errorf("GET %s with the database gone: %d, want 500", path, rec.Code)
		}
	}
	if served := since(before); !alert.fires(served) {
		t.Errorf("the alert stays silent with the database gone: %v", served)
	}
	if rec := serveRouter(app.Router, http.MethodGet, "/api/me", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/me without a cookie: %d, want 401", rec.Code)
	}
}
