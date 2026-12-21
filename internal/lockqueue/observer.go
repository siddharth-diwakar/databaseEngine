package lockqueue

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func observe(ctx context.Context, observer *pgx.Conn, sessions []*pgx.Conn, scenario string) (Sample, error) {
	roles := []string{"report", "migration", "lookup"}
	pids := make([]int32, len(sessions))
	names := make(map[int32]string, len(sessions))
	for i, session := range sessions {
		pids[i] = int32(session.PgConn().PID())
		names[pids[i]] = roles[i]
	}
	// Each poll is a new autocommit statement. Both edges must come from this
	// same query; never assemble a causal chain from different observations.
	rows, err := observer.Query(ctx, `SELECT a.pid, blocker.pid
		FROM pg_stat_activity AS a
		CROSS JOIN LATERAL unnest(pg_blocking_pids(a.pid)) AS blocker(pid)
		WHERE a.pid = ANY($1::integer[]) AND a.wait_event_type = 'Lock'
		ORDER BY a.pid, blocker.pid`, pids)
	if err != nil {
		return Sample{}, fmt.Errorf("sample blockers: %w", err)
	}
	defer rows.Close()
	sample := Sample{At: time.Now().UTC(), Scenario: scenario}
	for rows.Next() {
		var waiter, blocker int32
		if err := rows.Scan(&waiter, &blocker); err != nil {
			return Sample{}, fmt.Errorf("decode blocker edge: %w", err)
		}
		if names[waiter] != "" && names[blocker] != "" {
			sample.Edges = append(sample.Edges, Edge{Waiter: names[waiter], Blocker: names[blocker]})
		}
	}
	return sample, rows.Err()
}

func hasEdge(sample Sample, waiter, blocker string) bool {
	for _, edge := range sample.Edges {
		if edge.Waiter == waiter && edge.Blocker == blocker {
			return true
		}
	}
	return false
}
