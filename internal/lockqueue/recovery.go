package lockqueue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RecoveryResult preserves the failed attempt separately from the fresh retry.
// Completion timestamps are recorded only after the corresponding operation.
type RecoveryResult struct {
	TimeoutSQLState  string
	TimeoutAt        time.Time
	RolledBack       bool
	LookupReleasedAt time.Time
	ReportReleasedAt time.Time
	RetryCompletedAt time.Time
}

func timeoutRecovery(ctx context.Context, conns []*pgx.Conn, workers *sync.WaitGroup, result *Result) error {
	report, migration, lookup, observer := conns[0], conns[1], conns[2], conns[3]
	if _, err := migration.Exec(ctx, "SET lock_timeout = '200ms'"); err != nil {
		return fmt.Errorf("set migration lock budget: %w", err)
	}
	reportTx, err := beginReport(ctx, report, observer)
	if err != nil {
		return fmt.Errorf("begin timeout-case report: %w", err)
	}
	migrationTx, err := migration.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin timeout attempt: %w", err)
	}
	migrationDone := launch(workers, func() error {
		_, execErr := migrationTx.Exec(ctx, migrationSQL)
		return execErr
	})
	var lookupDone <-chan error
	var previous time.Time
	for {
		sample, err := observe(ctx, observer, conns[:3], "timeout")
		if err != nil {
			return err
		}
		result.Samples = append(result.Samples, sample)
		now := time.Now()
		if !previous.IsZero() && now.Sub(previous) > 250*time.Millisecond {
			return errors.New("observer gap exceeded 250ms during timeout case")
		}
		previous = now
		if hasEdge(sample, "migration", "report") {
			if lookupDone == nil {
				lookupDone = launch(workers, func() error {
					var balance int
					return lookup.QueryRow(ctx, "SELECT balance FROM accounts WHERE id = 2").Scan(&balance)
				})
			} else if hasEdge(sample, "lookup", "migration") {
				break
			}
		}
		if err := nextPoll(ctx, migrationDone, lookupDone); err != nil {
			return err
		}
	}
	err = await(ctx, migrationDone)
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "55P03" {
		if err != nil {
			return fmt.Errorf("expected migration lock timeout: %w", err)
		}
		return errors.New("migration unexpectedly succeeded while report remained open")
	}
	result.Recovery.TimeoutSQLState = pgerr.Code
	result.Recovery.TimeoutAt = time.Now().UTC()
	if err := migrationTx.Rollback(ctx); err != nil {
		return fmt.Errorf("roll back timed-out migration: %w", err)
	}
	if migration.PgConn().TxStatus() != 'I' {
		return errors.New("timed-out migration did not return to an idle transaction state")
	}
	result.Recovery.RolledBack = true
	if err := await(ctx, lookupDone); err != nil {
		return fmt.Errorf("lookup after migration timeout: %w", err)
	}
	if err := verifyReportLock(ctx, report, observer); err != nil {
		return fmt.Errorf("report must remain open after lookup recovers: %w", err)
	}
	result.Recovery.LookupReleasedAt = time.Now().UTC()
	sample, err := observe(ctx, observer, conns[:3], "timeout")
	if err != nil {
		return err
	}
	result.Samples = append(result.Samples, sample)
	if time.Since(previous) > 250*time.Millisecond {
		return errors.New("observer gap exceeded 250ms during timeout recovery")
	}
	if len(sample.Edges) != 0 {
		return errors.New("lock queue remained after migration timeout")
	}
	if err := reportTx.Commit(ctx); err != nil {
		return fmt.Errorf("release report before retry: %w", err)
	}
	result.Recovery.ReportReleasedAt = time.Now().UTC()
	// A failed attempt never qualifies as a successful migration. Retry the same
	// SQL in a fresh transaction only after the report's COMMIT has completed.
	retry, err := migration.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin fresh migration retry: %w", err)
	}
	if _, err := retry.Exec(ctx, migrationSQL); err != nil {
		return fmt.Errorf("execute migration retry: %w", err)
	}
	if err := retry.Commit(ctx); err != nil {
		return fmt.Errorf("commit migration retry: %w", err)
	}
	result.Recovery.RetryCompletedAt = time.Now().UTC()
	return nil
}
