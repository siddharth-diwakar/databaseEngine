package postgres

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// The fake engine tracks resources independently of the startup result, including
// cases where Docker creates a resource but its response is lost or interrupted.
type engine struct {
	t                  *testing.T
	fail               string
	label              string
	network, container bool
	removed            []string
	cancel             context.CancelFunc
	pulled             bool
}

func (e *engine) run(ctx context.Context, password string, args ...string) ([]byte, error) {
	e.t.Helper()
	operation := args[0]
	if operation == "network" || operation == "container" || operation == "image" {
		operation += " " + args[1]
	}
	if strings.HasSuffix(operation, " ls") {
		if args[0] == "container" && !slices.Contains(args, "--all") {
			e.t.Fatal("cleanup must also find stopped containers")
		}
		if ctx.Err() != nil || !slices.Contains(args, "label="+e.label) || e.label == "" {
			e.t.Fatal("cleanup must use a fresh context and this run's ownership label")
		}
		exists := (args[0] == "container" && e.container) || (args[0] == "network" && e.network)
		if exists {
			return []byte("owned-resource\n"), nil
		}
		return nil, nil
	}
	if strings.HasSuffix(operation, " rm") {
		if !slices.Contains(args, "owned-resource") {
			e.t.Fatal("removal must target only the selected owned resource")
		}
		e.removed = append(e.removed, args[0])
		if args[0] == "container" {
			e.container = false
		} else {
			e.network = false
		}
	}
	if operation == "network create" {
		e.network = true
		e.label = args[slices.Index(args, "--label")+1]
		if !slices.Contains(args, "--internal") {
			e.t.Fatal("database network must be internal")
		}
	}
	if operation == "run" {
		e.container = true
		if password == "" || slices.Contains(args, password) || !slices.Contains(args, "POSTGRES_PASSWORD") {
			e.t.Fatal("database password must be forwarded by environment variable name")
		}
		for _, required := range []string{"127.0.0.1::5432", "--read-only", "--cap-drop", "ALL", "--memory", "--cpus", "--pids-limit", Image} {
			if !slices.Contains(args, required) {
				e.t.Fatalf("missing isolation requirement %s", required)
			}
		}
		if e.cancel != nil {
			e.cancel()
		}
	}
	if operation == "pull" {
		e.pulled = true
		if len(args) != 2 || args[1] != Image {
			e.t.Fatal("must pull only the pinned image")
		}
	}
	if operation == "image inspect" && e.fail == "pull" {
		return nil, errors.New("image not cached")
	}
	if operation == e.fail {
		return nil, errors.New("simulated Docker failure")
	}
	if operation == "port" {
		return []byte("127.0.0.1:34567\n"), nil
	}
	return nil, nil
}

func TestStartAndIdempotentCleanup(t *testing.T) {
	e := &engine{t: t}
	db, err := start(context.Background(), e.run, func(_ context.Context, dsn string) error {
		address, err := url.Parse(dsn)
		if err != nil || address.Host != "127.0.0.1:34567" || address.User.Username() != "migcheck" {
			t.Fatal("unexpected database connection configuration")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if db.ConnectionString() == "" || !e.network || !e.container {
		t.Fatal("database not provisioned")
	}
	for range 2 {
		if err := db.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(e.removed, []string{"container", "network"}) {
		t.Fatalf("cleanup order or idempotency failed: %v", e.removed)
	}
}

func TestStartupFailuresCleanPartialResources(t *testing.T) {
	for _, failure := range []string{"info", "pull", "network create", "run", "port", "ready", "cancel"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e := &engine{t: t, fail: failure}
			if failure == "cancel" {
				e.cancel = cancel
			}
			db, err := start(ctx, e.run, func(ctx context.Context, _ string) error {
				if failure == "ready" {
					return errors.New("SQL readiness failed")
				}
				return ctx.Err()
			})
			if err == nil || db != nil {
				t.Fatal("failed startup must not return a usable database")
			}
			if e.network || e.container {
				t.Fatalf("startup failure leaked resources: network=%t container=%t", e.network, e.container)
			}
			if failure == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation was lost: %v", err)
			}
		})
	}
}

func TestImageCacheMissPullsPinnedImage(t *testing.T) {
	e := &engine{t: t, fail: "image inspect"}
	db, err := start(context.Background(), e.run, func(context.Context, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	if !e.pulled {
		t.Fatal("uncached image was not pulled")
	}
}

func TestRejectNonLocalPort(t *testing.T) {
	for _, port := range []string{"0.0.0.0:34567", "127.0.0.1:0", "127.0.0.1:99999", "127.0.0.1:1\n[::1]:1", "invalid"} {
		t.Run(port, func(t *testing.T) {
			e := &engine{t: t}
			run := func(ctx context.Context, password string, args ...string) ([]byte, error) {
				if args[0] == "port" {
					return []byte(port), nil
				}
				return e.run(ctx, password, args...)
			}
			_, err := start(context.Background(), run, func(context.Context, string) error {
				t.Fatal("must not connect to an invalid or non-local port")
				return nil
			})
			if err == nil || e.network || e.container {
				t.Fatal("invalid port must fail and clean resources")
			}
		})
	}
}

func TestCleanupReportsErrorsAndStillAttemptsNetwork(t *testing.T) {
	e := &engine{t: t, label: runLabel + "=test", network: true, container: true, fail: "container rm"}
	db := &Database{id: "test", run: e.run}
	if err := db.Close(context.Background()); err == nil {
		t.Fatal("cleanup error must be reported")
	}
	if !slices.Equal(e.removed, []string{"container", "network"}) {
		t.Fatalf("must attempt both removals: %v", e.removed)
	}
}

func TestLocalEngineRequirement(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		local    bool
	}{
		{"unix:///var/run/docker.sock", true},
		{"npipe:////./pipe/docker_engine", true},
		{"ssh://remote", false},
		{"tcp://127.0.0.1:2375", false},
		{"unix://remote/socket", false},
		{"unix:relative", false},
		{"", false},
	} {
		if got := isLocalEndpoint(tc.endpoint); got != tc.local {
			t.Errorf("endpoint %q: local=%t, want %t", tc.endpoint, got, tc.local)
		}
	}
	t.Setenv("DOCKER_HOST", "ssh://remote")
	t.Setenv("DOCKER_CONTEXT", "")
	if err := requireLocalEngine(context.Background()); err == nil {
		t.Fatal("must reject a remote engine before creating any resources")
	}
}
