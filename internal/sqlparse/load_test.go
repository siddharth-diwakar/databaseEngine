package sqlparse

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"migcheck/internal/gitplan"
)

func TestLoadChecksPlannedIdentityAndUsesCommittedSQL(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "GIT_") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_AUTHOR_NAME=migcheck-test", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=migcheck-test", "GIT_COMMITTER_EMAIL=test@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture Git: %v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(sql string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "db/migrations/1.sql"), []byte(sql), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--quiet", "--initial-branch=main")
	if err := os.MkdirAll(filepath.Join(repo, "db/migrations"), 0755); err != nil {
		t.Fatal(err)
	}
	write("SELECT 1;")
	git("add", "--all")
	git("commit", "--quiet", "-m", "base")
	base := git("rev-parse", "HEAD")
	plan, err := gitplan.Build(context.Background(), repo, base, base, "db/migrations")
	if err != nil {
		t.Fatal(err)
	}
	source, err := gitplan.Open(context.Background(), repo, base)
	if err != nil {
		t.Fatal(err)
	}
	write("SELECT 2;")
	git("add", "--all")
	git("commit", "--quiet", "-m", "different blob")
	other, err := gitplan.Open(context.Background(), repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	write("invalid worktree SQL")
	migration, err := Load(context.Background(), source, plan.Base[0])
	if err != nil || migration.BlobOID != plan.Base[0].BlobOID || migration.Statements[0].SQL() != "SELECT 1" {
		t.Fatalf("planned source was not preserved: %v", err)
	}
	if _, err := Load(context.Background(), other, plan.Base[0]); err == nil {
		t.Fatal("a different committed blob must not satisfy the plan")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Load(ctx, source, plan.Base[0]); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation was lost: %v", err)
	}
}
