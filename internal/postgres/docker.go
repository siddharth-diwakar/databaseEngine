// Package postgres manages a disposable Docker database for the bundled demo.
package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Image is the official PostgreSQL 17.12 multi-platform image, resolved from
// postgres:17-bookworm on 2026-12-20. Never silently replace it with a mutable tag.
const Image = "postgres@sha256:b05ed042e6779f57c6a9b67eb475035c254a7ac8b6dfb1280491aa5bd83da3b8"

const runLabel = "io.migcheck.run"

type command func(context.Context, string, ...string) ([]byte, error)

// Database owns one labeled container and internal network, with no host mounts.
type Database struct {
	id   string
	name string
	dsn  string
	run  command
}

func (db *Database) ConnectionString() string { return db.dsn }

// Start uses a local Docker engine and waits for an actual SQL connection.
// Startup failures also clean up partially created, run-owned resources.
func Start(ctx context.Context) (*Database, error) {
	if err := requireLocalEngine(ctx); err != nil {
		return nil, err
	}
	return start(ctx, docker, waitForSQL)
}

func requireLocalEngine(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	endpoint := os.Getenv("DOCKER_HOST")
	// Docker gives an explicit context precedence over DOCKER_HOST.
	if endpoint == "" || os.Getenv("DOCKER_CONTEXT") != "" {
		output, err := docker(ctx, "", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		if err != nil {
			return fmt.Errorf("inspect local Docker context: %w", err)
		}
		endpoint = strings.TrimSpace(string(output))
	}
	if !isLocalEndpoint(endpoint) {
		return errors.New("demo requires a local Docker engine over a Unix socket or Windows named pipe")
	}
	return nil
}

func isLocalEndpoint(endpoint string) bool {
	address, err := url.Parse(endpoint)
	return err == nil && address.Host == "" && strings.HasPrefix(address.Path, "/") &&
		(address.Scheme == "unix" || address.Scheme == "npipe")
}

func start(parent context.Context, run command, ready func(context.Context, string) error) (_ *Database, err error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	if _, err := run(ctx, "", "info", "--format", "{{.ServerVersion}}"); err != nil {
		return nil, fmt.Errorf("Docker is unavailable; start a local Docker engine: %w", err)
	}
	if _, err := run(ctx, "", "image", "inspect", Image); err != nil {
		if _, err := run(ctx, "", "pull", Image); err != nil {
			return nil, fmt.Errorf("pull pinned PostgreSQL image: %w", err)
		}
	}
	db := &Database{id: rand.Text(), run: run}
	db.name = "migcheck-" + db.id
	defer func() {
		if err != nil {
			err = errors.Join(err, db.Close(context.Background()))
		}
	}()
	label := runLabel + "=" + db.id
	if _, err = run(ctx, "", "network", "create", "--internal", "--label", label, db.name); err != nil {
		return nil, fmt.Errorf("create isolated database network: %w", err)
	}
	password := rand.Text()
	_, err = run(ctx, password, "run", "--detach", "--name", db.name,
		"--label", label, "--network", db.name, "--publish", "127.0.0.1::5432",
		"--user", "postgres", "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--cpus", "1", "--memory", "512m", "--pids-limit", "128",
		"--tmpfs", "/var/lib/postgresql/data:rw,noexec,nosuid,size=256m,mode=1777",
		"--tmpfs", "/var/run/postgresql:rw,noexec,nosuid,size=16m,mode=1777",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=16m,mode=1777",
		"--env", "POSTGRES_PASSWORD", "--env", "POSTGRES_USER=migcheck", "--env", "POSTGRES_DB=migcheck",
		"--env", "PGDATA=/var/lib/postgresql/data/pgdata", Image,
		"postgres", "-c", "max_connections=12", "-c", "shared_buffers=32MB")
	if err != nil {
		return nil, fmt.Errorf("start disposable PostgreSQL: %w", err)
	}
	port, err := run(ctx, "", "port", db.name, "5432/tcp")
	if err != nil {
		return nil, fmt.Errorf("locate database port: %w", err)
	}
	host, number, parseErr := net.SplitHostPort(strings.TrimSpace(string(port)))
	n, numberErr := strconv.Atoi(number)
	if parseErr != nil || numberErr != nil || host != "127.0.0.1" || n < 1 || n > 65535 {
		return nil, errors.New("Docker did not publish a single localhost database port")
	}
	address := &url.URL{Scheme: "postgres", User: url.UserPassword("migcheck", password),
		Host: net.JoinHostPort(host, number), Path: "/migcheck", RawQuery: "sslmode=disable"}
	db.dsn = address.String()
	if err = ready(ctx, db.dsn); err != nil {
		return nil, fmt.Errorf("wait for disposable PostgreSQL: %w", err)
	}
	return db, nil
}

// Close removes only resources matching this run's ownership label. It remains
// safe after partial startup, repeated calls, and cancellation of the run context.
func (db *Database) Close(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	var failures []error
	for _, kind := range []string{"container", "network"} {
		list := []string{kind, "ls", "--quiet"}
		if kind == "container" {
			list = append(list, "--all") // Include containers that exited during startup.
		}
		list = append(list, "--filter", "label="+runLabel+"="+db.id)
		ids, err := db.run(ctx, "", list...)
		if err == nil && len(strings.Fields(string(ids))) != 0 {
			args := []string{kind, "rm"}
			if kind == "container" {
				args = append(args, "--force", "--volumes")
			}
			_, err = db.run(ctx, "", append(args, strings.Fields(string(ids))...)...)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("remove run-owned %s (label %s=%s): %w", kind, runLabel, db.id, err))
		}
	}
	return errors.Join(failures...)
}

func docker(ctx context.Context, password string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = os.Environ()
	if password != "" {
		// Forward by variable name so the password never appears in argv or errors.
		cmd.Env = append(cmd.Env, "POSTGRES_PASSWORD="+password)
	}
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// Do not include Docker stderr, which can contain configuration or credentials.
	return output, err
}

func waitForSQL(ctx context.Context, dsn string) error {
	for {
		attempt, cancel := context.WithTimeout(ctx, time.Second)
		conn, err := pgx.Connect(attempt, dsn)
		if err == nil {
			err = conn.Ping(attempt)
			_ = conn.Close(attempt)
		}
		cancel()
		if err == nil {
			return nil
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
