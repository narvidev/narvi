// Package guardcount records, once per case, which registered guards a host
// evaluated and which refused (technical plan §33.6), and counts what it
// recorded.
//
// The case lives in Postgres (guard_cases, migrations/000208): a pull
// request and its head, or a session. A host that evaluates the same case
// again -- a verdict re-posted at the same head, a worker re-validating the
// same head every tick -- changes no row, so it counts nothing again. The
// counters add one for each row a record inserted and each refusal it set,
// and carry only bounded labels (guard, host, reason, readout): the case's
// identity stays in the row (§33.3).
//
// Counting never decides. A host records after it has answered for itself;
// a failed record is logged and changes nothing the host does or returns.
// A host that records in its own transaction (Record) writes in a savepoint
// of it, so a record that fails rolls back alone and the host's
// transaction carries on as if nothing had been recorded.
package guardcount

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/platform"
)

// meterName is this package's OTel meter, on the "narvi/<package>"
// convention.
const meterName = "narvi/guardcount"

// Store records one host evaluation and returns the rows it changed.
// *postgres.GuardCaseStore in production.
type Store interface {
	Record(ctx context.Context, c postgres.GuardCase) ([]postgres.GuardCaseChange, error)
}

// instruments are the three case counters, resolved once on the global
// meter provider: the recorder is built in the control plane's composition
// root and in tests, and one set of instruments serves them all.
type instruments struct {
	evaluated metric.Int64Counter
	refused   metric.Int64Counter
	hostCases metric.Int64Counter
}

var counters = sync.OnceValue(func() instruments {
	meter := otel.Meter(meterName)
	logger := platform.Logger(context.Background())
	evaluated, err := meter.Int64Counter(
		"guard_cases_evaluated_total",
		metric.WithDescription("Cases in which a registered guard was evaluated for the first time (technical plan §33.6): a case is a pull request at one head, or a session, recorded once in guard_cases, so a host evaluating the same case again adds nothing. Tagged by guard (internal/domain/guard.Key), host (the host operation: verdict_posted, merge_click, auto_merge_tick, turn_admitted) and readout (alert or appear, the registry's). Every registered guard and host starts at 0, so a guard never evaluated reads 0, not an absent series."),
		metric.WithUnit("{case}"),
	)
	if err != nil {
		logger.Error("guardcount: construct guard_cases_evaluated_total counter failed", "error", err)
	}
	refused, err := meter.Int64Counter(
		"guard_cases_refused_total",
		metric.WithDescription("Cases a registered guard refused, counted at the case's first refusal (technical plan §33.6): a floor ranking above the reported risk's baseline, a merge criterion unmet, unwaived and not waiting, a session bound the session guard refused for. A later refusal of the same case is not counted again. Tagged by guard, host, reason (one of the guard's registered reasons, or unrecognized) and readout. Every registered guard, host and reason starts at 0."),
		metric.WithUnit("{case}"),
	)
	if err != nil {
		logger.Error("guardcount: construct guard_cases_refused_total counter failed", "error", err)
	}
	hostCases, err := meter.Int64Counter(
		"guard_host_cases_total",
		metric.WithDescription("Cases a host operation ran, counted once per case whichever guards it evaluated (technical plan §33.6): the denominator a guard never evaluated is read against. Tagged by host. Every counted host starts at 0."),
		metric.WithUnit("{case}"),
	)
	if err != nil {
		logger.Error("guardcount: construct guard_host_cases_total counter failed", "error", err)
	}
	return instruments{evaluated: evaluated, refused: refused, hostCases: hostCases}
})

// Recorder records a host's evaluations and counts them. A nil Recorder
// records nothing.
type Recorder struct {
	store Store
	// inTx is store bound to a host's transaction (Record): a savepoint of
	// it, in production.
	inTx func(pgx.Tx) Store
}

// NewRecorder builds a Recorder on pool.
func NewRecorder(pool *pgxpool.Pool) *Recorder {
	store := postgres.NewGuardCaseStore(pool)
	r := NewRecorderWithStore(store)
	r.inTx = func(tx pgx.Tx) Store { return store.WithTx(tx) }
	return r
}

// NewRecorderWithStore builds a Recorder on store, and starts every
// registered series at 0: each case-counted guard at each of its hosts,
// each of its reasons there, and each counted host. Record writes through
// store too, whatever the transaction it is given.
func NewRecorderWithStore(store Store) *Recorder {
	seedZeroSeries(context.Background())
	return &Recorder{store: store, inTx: func(pgx.Tx) Store { return store }}
}

func seedZeroSeries(ctx context.Context) {
	c := counters()
	for _, g := range guard.Registry() {
		if g.Counting != guard.CountingCase {
			continue
		}
		for _, h := range g.Hosts {
			if c.evaluated != nil {
				c.evaluated.Add(ctx, 0, metric.WithAttributes(evaluatedAttrs(g, h)...))
			}
			for _, reason := range g.Reasons {
				if c.refused != nil {
					c.refused.Add(ctx, 0, metric.WithAttributes(refusedAttrs(g, h, reason)...))
				}
			}
		}
	}
	for _, h := range guard.CountedHosts() {
		if c.hostCases != nil {
			c.hostCases.Add(ctx, 0, metric.WithAttributes(attribute.String("host", string(h))))
		}
	}
}

// RecordAndCount records that host evaluated outcomes in subject's case,
// in a transaction of its own, and counts the rows the record changed. It
// never fails its caller: an invalid subject, an outcome the registry does
// not let host count, or a store error is logged, and nothing it could not
// record is counted.
func (r *Recorder) RecordAndCount(ctx context.Context, host guard.Host, subject guard.Subject, outcomes []guard.Outcome) {
	if r == nil {
		return
	}
	r.write(ctx, r.store, host, subject, outcomes).Count(ctx)
}

// Record records that host evaluated outcomes in subject's case, in a
// savepoint of tx, the host's own transaction: the case commits with tx, or
// rolls back with it. It returns what the record changed, for the host to
// count (Pending.Count) once tx commits, or right after the record when
// its commit is its caller's. It never fails tx: an invalid subject or an
// outcome the registry does not let host count is logged and not written,
// as RecordAndCount says, and a statement that fails is logged and rolled
// back to the savepoint, nothing then counted and tx carrying on as if
// nothing had been recorded. A nil Recorder records nothing.
func (r *Recorder) Record(ctx context.Context, tx pgx.Tx, host guard.Host, subject guard.Subject, outcomes []guard.Outcome) Pending {
	if r == nil {
		return Pending{}
	}
	return r.write(ctx, r.inTx(tx), host, subject, outcomes)
}

// Pending is what a record changed, not counted yet. Its zero value counts
// nothing.
type Pending struct {
	host    guard.Host
	changes []postgres.GuardCaseChange
}

// Count adds one for each row the record changed (count).
func (p Pending) Count(ctx context.Context) {
	count(ctx, p.host, p.changes)
}

// write records outcomes in subject's case through store, and returns what
// it changed; see RecordAndCount for what it logs instead of failing.
func (r *Recorder) write(ctx context.Context, store Store, host guard.Host, subject guard.Subject, outcomes []guard.Outcome) Pending {
	logger := platform.Logger(ctx)
	if !subject.Valid() {
		logger.Warn("guardcount: a case with no subject is not recorded", "host", string(host), "subject_kind", string(subject.Kind), "subject_ref", subject.Ref)
		return Pending{}
	}
	writes := []postgres.GuardCaseWrite{{Guard: guard.HostCaseGuard}}
	for _, o := range outcomes {
		g, ok := guard.Lookup(o.Guard)
		if !ok || g.Counting != guard.CountingCase || !hosts(g, host) {
			logger.Error("guardcount: an outcome the registry does not count at this host is not recorded", "host", string(host), "guard", string(o.Guard))
			continue
		}
		w := postgres.GuardCaseWrite{Guard: string(o.Guard)}
		if o.Refused {
			w.RefusedReason = string(o.Reason)
		}
		writes = append(writes, w)
	}
	changes, err := store.Record(ctx, postgres.GuardCase{
		Host:        string(host),
		SubjectKind: string(subject.Kind),
		SubjectRef:  subject.Ref,
		SubjectRev:  subject.Rev,
		Writes:      writes,
	})
	if err != nil {
		logger.Warn("guardcount: recording the case failed; nothing is counted and the host's answer stands",
			"host", string(host), "subject_ref", subject.Ref, "subject_rev", subject.Rev, "error", err)
		return Pending{}
	}
	return Pending{host: host, changes: changes}
}

// count adds one for each row a record changed: a host row inserted is a
// host case, a guard row inserted an evaluation, a refusal set a refusal.
func count(ctx context.Context, host guard.Host, changes []postgres.GuardCaseChange) {
	c := counters()
	for _, ch := range changes {
		if ch.Guard == guard.HostCaseGuard {
			if ch.Inserted && c.hostCases != nil {
				c.hostCases.Add(ctx, 1, metric.WithAttributes(attribute.String("host", string(host))))
			}
			continue
		}
		g, ok := guard.Lookup(guard.Key(ch.Guard))
		if !ok {
			continue
		}
		if ch.Inserted && c.evaluated != nil {
			c.evaluated.Add(ctx, 1, metric.WithAttributes(evaluatedAttrs(g, host)...))
		}
		if ch.RefusedReason != "" && c.refused != nil {
			c.refused.Add(ctx, 1, metric.WithAttributes(refusedAttrs(g, host, guard.Reason(ch.RefusedReason))...))
		}
	}
}

func evaluatedAttrs(g guard.Guard, host guard.Host) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("guard", string(g.Key)),
		attribute.String("host", string(host)),
		attribute.String("readout", string(g.Readout)),
	}
}

func refusedAttrs(g guard.Guard, host guard.Host, reason guard.Reason) []attribute.KeyValue {
	return append(evaluatedAttrs(g, host), attribute.String("reason", string(reason)))
}

// hosts reports whether g is evaluated by host.
func hosts(g guard.Guard, host guard.Host) bool {
	for _, h := range g.Hosts {
		if h == host {
			return true
		}
	}
	return false
}
