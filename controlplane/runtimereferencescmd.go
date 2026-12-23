package controlplane

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/runtimereferences"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// runRuntimeReferencesCommand is the "runtime-references" subcommand
// (technical plan §45.3, docs/DECISIONS.md): `control-plane
// runtime-references [-json]` prints every stored model and effort pi
// cannot run, as text or, with -json, as one JSON document
// (internal/app/runtimereferences), and every environment variable stored
// for a session that the sandbox agent drops for its name: a sandbox
// secret's, an automation's, or one an MCP server, a cloud identity binding
// or a cluster binding names. An operator runs it before pi becomes
// the default runtime and again before OpenCode is removed. It reads the
// configuration as serve does (pi's offer, its default model, the deep
// review path's model), refuses a server below the supported floor, then
// reads every stored reference, the models added in Settings they name, and
// every stored variable name, never a value, in one read-only, repeatable-read transaction; it applies no
// migration and writes nothing. A refused reference is reported, never an
// error: the command fails only when it cannot read or write.
func runRuntimeReferencesCommand(ctx context.Context, args []string, w io.Writer) error {
	fs := flag.NewFlagSet("runtime-references", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the report as one JSON document")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("control-plane runtime-references: unexpected argument %q (usage: control-plane runtime-references [-json])", fs.Arg(0))
	}

	cfg, err := platform.Load()
	if err != nil {
		return err
	}
	offer, err := cfg.RuntimeOffer()
	if err != nil {
		return err
	}
	pin, err := piruntime.Pin()
	if err != nil {
		return fmt.Errorf("read pi's pinned version: %w", err)
	}

	pool, err := postgres.NewPoolWithMaxConns(ctx, cfg.DatabaseURL, cfg.DBPoolMaxConns)
	if err != nil {
		return fmt.Errorf("open postgres pool: %w", err)
	}
	defer pool.Close()
	if err := requireSupportedPostgres(ctx, pool, cfg.Timeouts.PostgresVersionCheckTimeout); err != nil {
		return err
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("control-plane runtime-references: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	store := postgres.NewRuntimeReferenceStore(pool).WithTx(tx)
	stored, err := store.Stored(ctx)
	if err != nil {
		return fmt.Errorf("control-plane runtime-references: %w", err)
	}
	names, err := store.Names(ctx)
	if err != nil {
		return fmt.Errorf("control-plane runtime-references: %w", err)
	}
	refs := slices.Concat(stored, runtimereferences.Configured(cfg.PiDefaultModel, cfg.ReviewModelDeep))
	resolver := modelcatalog.NewResolver(pin.PiVersion, cfg.Timeouts.AddedModelProbeMaxInconclusive)
	report, err := runtimereferences.Check(ctx, refs, runtimereferences.PiAsOffered(offer), resolver, postgres.NewAddedModelStore(pool).WithTx(tx))
	if err != nil {
		return fmt.Errorf("control-plane runtime-references: %w", err)
	}

	report.CheckNames(names)

	if *asJSON {
		return report.WriteJSON(w)
	}
	return report.WriteText(w)
}
