package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"migcheck/internal/lockqueue"
	"migcheck/internal/postgres"
)

const usage = "Usage: migcheck demo lock-queue"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, demo)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, errout io.Writer, execute func(context.Context, io.Writer, io.Writer) int) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprintln(out, usage)
		return 0
	}
	if len(args) != 2 || args[0] != "demo" || args[1] != "lock-queue" {
		fmt.Fprintln(errout, usage)
		return 2
	}
	return execute(ctx, out, errout)
}

func demo(ctx context.Context, out, errout io.Writer) (code int) {
	fmt.Fprintln(out, "Starting disposable PostgreSQL...")
	db, err := postgres.Start(ctx)
	if err != nil {
		fmt.Fprintln(errout, "INCONCLUSIVE:", err)
		return 2
	}
	defer func() {
		if err := db.Close(context.Background()); err != nil {
			fmt.Fprintln(errout, "Cleanup failed:", err)
			if code == 0 {
				code = 2
			}
		}
	}()
	fmt.Fprintln(out, "Image:", postgres.Image)
	result, err := lockqueue.Run(ctx, db.ConnectionString())
	for i, sample := range result.Samples {
		for _, edge := range sample.Edges {
			fmt.Fprintf(out, "%s sample=%d %s -> %s\n", sample.At.Format(time.RFC3339Nano), i+1, edge.Waiter, edge.Blocker)
		}
	}
	if err != nil {
		fmt.Fprintln(errout, "INCONCLUSIVE:", diagnostic(err))
		return 2
	}
	if !result.ControlCompleted || !result.AdverseCompleted {
		fmt.Fprintln(errout, "FAIL: demo did not reproduce both expected outcomes")
		return 1
	}
	fmt.Fprintln(out, "Adverse verdict: FAIL — lookup queued behind migration and report for at least 800 ms.")
	fmt.Fprintln(out, "Control: PASS — lookup completed while the report remained open.")
	fmt.Fprintln(out, "Demo: both expected outcomes reproduced.")
	return 0
}

func diagnostic(err error) string {
	if errors.Is(err, context.Canceled) {
		return "run cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "run exceeded its time budget"
	}
	var pgerr *pgconn.PgError
	if errors.As(err, &pgerr) {
		return "database operation failed (SQLSTATE " + pgerr.Code + ")"
	}
	return "required demo observations were not completed"
}
