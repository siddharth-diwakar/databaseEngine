package lockqueue

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestRunReproducesChainControlAndRecovery(t *testing.T) {
	connectionString := disposablePostgres(t)
	result, err := Run(context.Background(), connectionString)
	if err != nil {
		t.Fatal(err)
	}
	if !result.ControlCompleted || !result.AdverseCompleted {
		t.Fatalf("incomplete scenarios: %+v", result)
	}
	if len(result.Samples) == 0 || len(result.Samples[0].Edges) != 0 {
		t.Fatal("control must complete without a blocker edge")
	}
	var first, last time.Time
	for _, sample := range result.Samples {
		if sample.Scenario != "adverse" || !hasEdge(sample, "lookup", "migration") || !hasEdge(sample, "migration", "report") {
			continue
		}
		if first.IsZero() {
			first = sample.At
		}
		last = sample.At
		t.Logf("%s lookup -> migration -> report", sample.At.Format(time.RFC3339Nano))
	}
	if first.IsZero() || last.Sub(first) < holdInterval {
		t.Fatalf("same-sample chain observed for %s; want at least %s", last.Sub(first), holdInterval)
	}
	var timeoutChain bool
	for _, sample := range result.Samples {
		if sample.Scenario == "timeout" && hasEdge(sample, "lookup", "migration") && hasEdge(sample, "migration", "report") {
			timeoutChain = true
		}
	}
	recovery := result.Recovery
	if !timeoutChain || recovery.TimeoutSQLState != "55P03" || !recovery.RolledBack {
		t.Fatalf("missing timeout and rollback evidence: %+v", recovery)
	}
	if !recovery.LookupReleasedAt.After(recovery.TimeoutAt) ||
		!recovery.ReportReleasedAt.After(recovery.LookupReleasedAt) ||
		!recovery.RetryCompletedAt.After(recovery.ReportReleasedAt) {
		t.Fatalf("lookup must recover before report release and committed retry: %+v", recovery)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, connectionString)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM accounts WHERE last_reward_at IS NULL").Scan(&count); err != nil || count != 2 {
		t.Fatalf("retry must commit the column without changing account rows: count=%d error=%v", count, err)
	}
	assertNoDemoSessions(t, connectionString)
}

func TestRunDeadlineCleansUp(t *testing.T) {
	connectionString := disposablePostgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	result, err := Run(ctx, connectionString)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want deadline exceeded", err)
	}
	if result.AdverseCompleted {
		t.Fatal("interrupted adverse case must not succeed")
	}
	assertNoDemoSessions(t, connectionString)
}

func TestRunCancelledBeforeConnecting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := Run(ctx, "host=127.0.0.1 port=1 user=migcheck dbname=postgres sslmode=disable")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context cancellation", err)
	}
	if result.ControlCompleted || result.AdverseCompleted {
		t.Fatal("cancelled run must not succeed")
	}
}

func assertNoDemoSessions(t *testing.T, connectionString string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, connectionString)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
		WHERE application_name LIKE 'migcheck-%'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("demo leaked %d sessions", count)
	}
}

// Each integration test starts a private cluster with Unix sockets only. The
// helper never reads a connection URL or connects to an existing user database.
func disposablePostgres(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("MIGCHECK_TEST_POSTGRES_BIN")
	if bin == "" {
		t.Skip("set MIGCHECK_TEST_POSTGRES_BIN to a PostgreSQL 17 bin directory for integration tests")
	}
	version, err := exec.Command(filepath.Join(bin, "postgres"), "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(version), "(PostgreSQL) 17.") {
		t.Fatalf("PostgreSQL 17 required: %s (error: %v)", version, err)
	}
	// Keep Unix socket paths short enough for macOS as well as Linux.
	root, err := os.MkdirTemp("/tmp", "migcheck-pg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	data := filepath.Join(root, "data")
	command := func(name string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, filepath.Join(bin, name), args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, output)
		}
	}
	command("initdb", "-D", data, "-U", "migcheck", "--auth=trust", "--no-locale", "-E", "UTF8")
	// Register shutdown before attempting startup so a partial start is cleaned up.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, filepath.Join(bin, "pg_ctl"),
			"-D", data, "-m", "immediate", "-w", "-t", "10", "stop").CombinedOutput()
		if err != nil {
			t.Errorf("stop disposable PostgreSQL: %v\n%s", err, output)
		}
	})
	command("pg_ctl", "-D", data, "-l", filepath.Join(root, "postgres.log"),
		"-o", "-F -h '' -k "+root, "-w", "-t", "10", "start")
	return "host=" + root + " user=migcheck dbname=postgres sslmode=disable"
}
