package postgres

import (
	"context"
	"os"
	"strings"
	"testing"

	"migcheck/internal/lockqueue"
)

func TestDockerDemo(t *testing.T) {
	if os.Getenv("MIGCHECK_TEST_DOCKER") != "1" {
		t.Skip("set MIGCHECK_TEST_DOCKER=1 to test with a local Docker engine")
	}
	ctx := context.Background()
	db, err := Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	for _, check := range []struct {
		args []string
		want string
	}{
		{[]string{"network", "inspect", "--format", "{{.Internal}}", db.name}, "true"},
		{[]string{"inspect", "--format", "{{.HostConfig.ReadonlyRootfs}} {{.HostConfig.Privileged}} {{.Config.User}}", db.name}, "true false postgres"},
	} {
		output, err := docker(ctx, "", check.args...)
		if err != nil || strings.TrimSpace(string(output)) != check.want {
			t.Fatalf("Docker isolation check failed: got %q, want %q (error: %v)", output, check.want, err)
		}
	}
	result, err := lockqueue.Run(ctx, db.ConnectionString())
	if err != nil || !result.ControlCompleted || !result.AdverseCompleted || result.Recovery.RetryCompletedAt.IsZero() {
		t.Fatalf("Docker demo did not reproduce expected outcomes: %v", err)
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"container", "network"} {
		args := []string{kind, "ls", "--quiet"}
		if kind == "container" {
			args = append(args, "--all")
		}
		ids, err := docker(ctx, "", append(args, "--filter", "label="+runLabel+"="+db.id)...)
		if err != nil || strings.TrimSpace(string(ids)) != "" {
			t.Fatalf("run-owned %s remains after cleanup (error: %v)", kind, err)
		}
	}
}
