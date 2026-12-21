// Package lockqueue reproduces the migration lock queue and its matched control.
// Callers must supply a fresh, disposable PostgreSQL database.
package lockqueue

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	pollInterval = 50 * time.Millisecond
	holdInterval = 800 * time.Millisecond
	migrationSQL = "ALTER TABLE accounts ADD COLUMN last_reward_at timestamptz"
)

// Edge records a waiter and its blocker in a single observer snapshot.
type Edge struct {
	Waiter  string
	Blocker string
}

// Sample contains the edges observed together, timestamped in UTC.
type Sample struct {
	At       time.Time
	Scenario string
	Edges    []Edge
}

// Result retains evidence and progress, including when Run returns an error.
// The adverse case represents a migration failure, even when the demo succeeds.
type Result struct {
	Samples          []Sample
	ControlCompleted bool
	AdverseCompleted bool
	Recovery         RecoveryResult
}

// Run verifies the control, the adverse lock chain held for at least 800ms,
// and recovery through a rolled-back timeout followed by a completed retry.
// It uses exactly four dedicated connections and never relies on a sleep to
// establish a lock precondition. A bounded context also protects cleanup.
func Run(parent context.Context, connectionString string) (result Result, err error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	var workers sync.WaitGroup
	var conns []*pgx.Conn
	defer func() {
		cancel()
		workers.Wait()
		cleanup, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		for _, conn := range conns {
			_ = conn.Close(cleanup)
		}
	}()

	roles := []string{"report", "migration", "lookup", "observer"}
	for _, role := range roles {
		config, parseErr := pgx.ParseConfig(connectionString)
		if parseErr != nil {
			return result, fmt.Errorf("parse disposable database configuration: %w", parseErr)
		}
		config.RuntimeParams["application_name"] = "migcheck-" + role
		config.RuntimeParams["statement_timeout"] = "5000"
		conn, connectErr := pgx.ConnectConfig(ctx, config)
		if connectErr != nil {
			return result, fmt.Errorf("connect %s: %w", role, connectErr)
		}
		conns = append(conns, conn)
	}
	report, migration, lookup, observer := conns[0], conns[1], conns[2], conns[3]
	if _, err = observer.Exec(ctx, `CREATE TABLE accounts (id integer PRIMARY KEY, balance integer NOT NULL);
		INSERT INTO accounts VALUES (1, 100), (2, 200)`); err != nil {
		return result, fmt.Errorf("create disposable fixture: %w", err)
	}

	// Run the control first so both cases start with the original schema.
	for _, adverse := range []bool{false, true} {
		tx, beginErr := beginReport(ctx, report, observer)
		if beginErr != nil {
			return result, fmt.Errorf("begin report: %w", beginErr)
		}
		var migrationDone <-chan error
		if adverse {
			migrationDone = launch(&workers, func() error {
				_, execErr := migration.Exec(ctx, migrationSQL)
				return execErr
			})
			for {
				sample, sampleErr := observe(ctx, observer, conns[:3], "adverse")
				if sampleErr != nil {
					return result, sampleErr
				}
				result.Samples = append(result.Samples, sample)
				if hasEdge(sample, "migration", "report") {
					break
				}
				if err = nextPoll(ctx, migrationDone, nil); err != nil {
					return result, err
				}
			}
		}

		lookupDone := launch(&workers, func() error {
			var value int
			return lookup.QueryRow(ctx, "SELECT balance FROM accounts WHERE id = 2").Scan(&value)
		})
		if adverse {
			var chainSince time.Time
			var previous time.Time
			for {
				sample, sampleErr := observe(ctx, observer, conns[:3], "adverse")
				if sampleErr != nil {
					return result, sampleErr
				}
				result.Samples = append(result.Samples, sample)
				now := time.Now()
				if !previous.IsZero() && now.Sub(previous) > 250*time.Millisecond {
					return result, fmt.Errorf("observer gap exceeded 250ms during migration")
				}
				previous = now
				if hasEdge(sample, "lookup", "migration") && hasEdge(sample, "migration", "report") {
					if chainSince.IsZero() {
						chainSince = now
					}
					if now.Sub(chainSince) >= holdInterval {
						break
					}
				} else if !chainSince.IsZero() {
					return result, fmt.Errorf("observed blocker chain disappeared before hold interval")
				}
				if err = nextPoll(ctx, migrationDone, lookupDone); err != nil {
					return result, err
				}
			}
		} else {
			if err = await(ctx, lookupDone); err != nil {
				return result, fmt.Errorf("control lookup: %w", err)
			}
			sample, sampleErr := observe(ctx, observer, conns[:3], "control")
			if sampleErr != nil {
				return result, sampleErr
			}
			result.Samples = append(result.Samples, sample)
			if len(sample.Edges) != 0 || report.PgConn().TxStatus() != 'T' {
				return result, fmt.Errorf("control did not complete beside an open report")
			}
			result.ControlCompleted = true
		}
		if err = tx.Commit(ctx); err != nil {
			return result, fmt.Errorf("release report: %w", err)
		}
		if adverse {
			if err = await(ctx, migrationDone); err != nil {
				return result, fmt.Errorf("migration after report release: %w", err)
			}
			if err = await(ctx, lookupDone); err != nil {
				return result, fmt.Errorf("lookup after report release: %w", err)
			}
			result.AdverseCompleted = true
		}
	}
	// Restore the original fixture before repeating the same migration with a
	// short lock budget. All operations from the adverse case have finished.
	if _, err = migration.Exec(ctx, "ALTER TABLE accounts DROP COLUMN last_reward_at"); err != nil {
		return result, fmt.Errorf("restore fixture before timeout case: %w", err)
	}
	err = timeoutRecovery(ctx, conns, &workers, &result)
	return result, err
}

func beginReport(ctx context.Context, report, observer *pgx.Conn) (pgx.Tx, error) {
	tx, err := report.Begin(ctx)
	if err != nil {
		return nil, err
	}
	var balance int
	if err := tx.QueryRow(ctx, "SELECT balance FROM accounts WHERE id = 1").Scan(&balance); err != nil {
		return nil, fmt.Errorf("read report account: %w", err)
	}
	if err := verifyReportLock(ctx, report, observer); err != nil {
		return nil, err
	}
	return tx, nil
}

func verifyReportLock(ctx context.Context, report, observer *pgx.Conn) error {
	var granted bool
	err := observer.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks
		WHERE pid = $1 AND relation = 'accounts'::regclass
		AND mode = 'AccessShareLock' AND granted)`, report.PgConn().PID()).Scan(&granted)
	if err != nil {
		return fmt.Errorf("observe report read lock: %w", err)
	}
	if !granted || report.PgConn().TxStatus() != 'T' {
		return fmt.Errorf("report read lock not established")
	}
	return nil
}

func launch(workers *sync.WaitGroup, fn func() error) <-chan error {
	done := make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		done <- fn()
	}()
	return done
}

func await(ctx context.Context, done <-chan error) error {
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func nextPoll(ctx context.Context, migrationDone, lookupDone <-chan error) error {
	timer := time.NewTimer(pollInterval)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case err := <-migrationDone:
		return prematureCompletion("migration", err)
	case err := <-lookupDone:
		return prematureCompletion("lookup", err)
	}
}

func prematureCompletion(role string, err error) error {
	if err != nil {
		return fmt.Errorf("%s failed before report release: %w", role, err)
	}
	return fmt.Errorf("%s completed before report release", role)
}
