package config

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadPinsBasePolicyAndInputs(t *testing.T) {
	f := configFixture(t)
	base := f.commit("reviewed base")
	f.write(FileName, strings.Replace(validYAML, "max_app_lock_wait_ms: 500", "max_app_lock_wait_ms: 500000", 1))
	f.remove(".migcheck/queries/get_balance.sql")
	f.remove(".migcheck/probes/current.sql")
	f.commit("candidate weakens policy and deletes old client inputs")
	f.write(FileName, "invalid: worktree")
	loaded, err := Load(context.Background(), f.dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Config.Policy.MaxAppLockWaitMS != 500 || loaded.Source.CommitID() != base || loaded.File.BlobOID == "" ||
		loaded.Seed.BlobOID == "" || len(loaded.Queries) != 2 || len(loaded.Probes) != 1 {
		t.Fatalf("base inputs were not retained: %+v", loaded)
	}
	data, err := loaded.Source.Read(context.Background(), loaded.Queries[0].Path)
	if err != nil || string(data) != "SELECT balance FROM accounts WHERE id = $1;" {
		t.Fatalf("base SQL must remain readable independently of candidate/worktree: %v", err)
	}
}

func TestLoadRejectsMissingAndUnsafeInputs(t *testing.T) {
	for _, name := range []string{FileName, ".migcheck/seed.sql", ".migcheck/queries/get_balance.sql", ".migcheck/probes", "db/migrations"} {
		for _, change := range []string{"missing", "symlink"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				f := configFixture(t)
				f.remove(name)
				if change == "symlink" {
					if err := os.Symlink("elsewhere", filepath.Join(f.dir, name)); err != nil {
						t.Fatal(err)
					}
				}
				base := f.commit("invalid base input")
				if _, err := Load(context.Background(), f.dir, base); err == nil {
					t.Fatal("invalid required input must be rejected")
				}
			})
		}
	}
	for _, badPath := range []string{"../seed.sql", "/seed.sql", `C:\seed.sql`, "./seed.sql"} {
		f := configFixture(t)
		f.write(FileName, strings.Replace(validYAML, ".migcheck/seed.sql", badPath, 1))
		base := f.commit("escaping input path")
		if _, err := Load(context.Background(), f.dir, base); err == nil || !strings.Contains(err.Error(), "database.seed") {
			t.Fatalf("expected database.seed path error, got %v", err)
		}
	}
}

func TestLoadPreservesEmptyProbesAndCancellation(t *testing.T) {
	f := configFixture(t)
	f.remove(".migcheck/probes/current.sql")
	f.write(".migcheck/probes/.keep", "")
	base := f.commit("empty required probe set")
	loaded, err := Load(context.Background(), f.dir, base)
	if err != nil || len(loaded.Probes) != 0 {
		t.Fatalf("empty probes must remain visible for coverage evaluation: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Load(ctx, f.dir, base); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation was lost: %v", err)
	}
}

func TestLoadRejectsOversizedConfigBlob(t *testing.T) {
	f := configFixture(t)
	f.write(FileName, strings.Repeat("#", maxConfigBytes+1))
	base := f.commit("oversized configuration")
	if _, err := Load(context.Background(), f.dir, base); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected an input size error before decoding: %v", err)
	}
}

type configRepo struct {
	t   *testing.T
	dir string
}

func configFixture(t *testing.T) configRepo {
	t.Helper()
	f := configRepo{t: t, dir: t.TempDir()}
	f.git("init", "--quiet", "--initial-branch=main")
	for name, content := range map[string]string{
		FileName: validYAML, "db/migrations/0001_accounts.sql": "CREATE TABLE accounts(id integer, balance integer);",
		".migcheck/seed.sql":                  "INSERT INTO accounts VALUES (1, 100);",
		".migcheck/queries/get_balance.sql":   "SELECT balance FROM accounts WHERE id = $1;",
		".migcheck/queries/redeem_points.sql": "UPDATE accounts SET balance = balance - 1 WHERE id = $1;",
		".migcheck/probes/current.sql":        "SELECT true;",
	} {
		f.write(name, content)
	}
	return f
}

func (f configRepo) write(name, content string) {
	f.t.Helper()
	file := filepath.Join(f.dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0644); err != nil {
		f.t.Fatal(err)
	}
}

func (f configRepo) remove(name string) {
	f.t.Helper()
	if err := os.RemoveAll(filepath.Join(f.dir, name)); err != nil {
		f.t.Fatal(err)
	}
}

func (f configRepo) commit(message string) string {
	f.t.Helper()
	f.git("add", "--all")
	f.git("commit", "--quiet", "-m", message)
	return f.git("rev-parse", "HEAD")
}

func (f configRepo) git(args ...string) string {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", f.dir, "-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GIT_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=migcheck-test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=migcheck-test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	output, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("fixture Git failed: %v\n%s", err, output)
	}
	return strings.TrimSpace(string(output))
}
