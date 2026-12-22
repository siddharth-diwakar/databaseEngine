package gitplan

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const migrationDir = "db/migrations"

func TestBuildOrdersAppendedVersionsAndIgnoresWorktree(t *testing.T) {
	f := newFixture(t, map[string]string{"db/migrations/1_accounts.sql": "SELECT 1;"})
	base := f.commit("base")
	f.write("db/migrations/10_index.SQL", "SELECT 10;")
	f.write("db/migrations/nested/2_column.sql", "SELECT 2;")
	candidate := f.commit("candidate")
	// These uncommitted changes must neither rewrite nor extend the plan.
	f.write("db/migrations/1_accounts.sql", "SELECT 'uncommitted';")
	f.write("db/migrations/999_untracked.sql", "SELECT 999;")
	plan, err := Build(context.Background(), f.dir, base, "HEAD", migrationDir)
	if err != nil {
		t.Fatal(err)
	}
	if plan.BaseCommit != base || plan.CandidateCommit != candidate || len(plan.Base) != 1 || len(plan.Pending) != 2 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if plan.Pending[0].Version != 2 || plan.Pending[1].Version != 10 {
		t.Fatalf("versions must be numerically ordered: %+v", plan.Pending)
	}
	for _, file := range append(plan.Base, plan.Pending...) {
		if !validOID(file.BlobOID) {
			t.Fatalf("missing immutable blob ID for %q", file.Path)
		}
	}
}

func TestBuildRejectsHistoricalChanges(t *testing.T) {
	for _, change := range []string{"edit", "delete", "rename", "mode", "insert", "duplicate", "invalid version", "symlink", "directory symlink", "ancestor symlink"} {
		t.Run(change, func(t *testing.T) {
			f := newFixture(t, map[string]string{"db/migrations/0002_accounts.sql": "SELECT 2;", "db/migrations/.keep": ""})
			base := f.commit("base")
			name := "db/migrations/0002_accounts.sql"
			want := name
			switch change {
			case "edit":
				f.write(name, "SELECT 3;")
			case "delete":
				f.remove(name)
			case "rename":
				f.remove(name)
				f.write("db/migrations/0002_renamed.sql", "SELECT 2;")
			case "mode":
				if err := os.Chmod(filepath.Join(f.dir, name), 0755); err != nil {
					t.Fatal(err)
				}
			case "insert":
				want = "db/migrations/0001_earlier.sql"
				f.write(want, "SELECT 1;")
			case "duplicate":
				want = "db/migrations/2_duplicate.sql"
				f.write(want, "SELECT 2;")
			case "invalid version":
				want = "db/migrations/missing_version.sql"
				f.write(want, "SELECT 3;")
			case "symlink", "directory symlink", "ancestor symlink":
				if change == "directory symlink" {
					name = migrationDir
				} else if change == "ancestor symlink" {
					name = "db"
				}
				want = name
				f.remove(name)
				if err := os.Symlink("elsewhere", filepath.Join(f.dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			candidate := f.commit("candidate")
			_, err := Build(context.Background(), f.dir, base, candidate, migrationDir)
			if err == nil || !strings.Contains(err.Error(), strconv.Quote(want)) {
				t.Fatalf("expected file-specific rejection mentioning %q, got %v", want, err)
			}
		})
	}
}

func TestBuildValidatesBothSnapshotsBeforeSkip(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		valid bool
	}{
		{"unchanged", map[string]string{"db/migrations/0001_accounts.sql": "SELECT 1;"}, true},
		{"empty fixture", map[string]string{"db/migrations/.keep": ""}, true},
		{"missing directory", map[string]string{"README.md": "empty repo"}, false},
		{"invalid version", map[string]string{"db/migrations/accounts.sql": "SELECT 1;"}, false},
		{"overflow", map[string]string{"db/migrations/18446744073709551616_accounts.sql": "SELECT 1;"}, false},
		{"duplicate baseline", map[string]string{"db/migrations/1_a.sql": "SELECT 1;", "db/migrations/0001_b.sql": "SELECT 1;"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.files)
			base := f.commit("base")
			f.write("README.md", "unrelated change")
			candidate := f.commit("candidate")
			plan, err := Build(context.Background(), f.dir, base, candidate, migrationDir)
			if tc.valid {
				if err != nil || len(plan.Pending) != 0 || plan.BaseCommit != base || plan.CandidateCommit != candidate {
					t.Fatalf("expected validated SKIP plan, got %+v, %v", plan, err)
				}
			} else if err == nil {
				t.Fatal("invalid baseline must not yield SKIP")
			}
		})
	}
}

func TestBuildRejectsMissingAndOptionLikeRevisions(t *testing.T) {
	f := newFixture(t, map[string]string{"db/migrations/1.sql": "SELECT 1;"})
	base := f.commit("base")
	for _, revision := range []string{"", "missing-revision", "--all", base + ":db/migrations/1.sql"} {
		for _, role := range []string{"base", "candidate"} {
			left, right := base, base
			if role == "base" {
				left = revision
			} else {
				right = revision
			}
			_, err := Build(context.Background(), f.dir, left, right, migrationDir)
			if err == nil || !strings.Contains(err.Error(), role) {
				t.Errorf("%s revision %q: expected labeled error, got %v", role, revision, err)
			}
		}
	}
}

func TestBuildUsesLiteralDirectoryAndEscapesDiagnostics(t *testing.T) {
	directory := "db/[migrations] with spaces"
	f := newFixture(t, map[string]string{directory + "/1.sql": "SELECT 1;"})
	base := f.commit("base")
	name := directory + "/2_new\nline.sql"
	f.write(name, "SELECT 2;")
	candidate := f.commit("candidate")
	plan, err := Build(context.Background(), f.dir, base, candidate, directory)
	if err != nil || len(plan.Pending) != 1 || plan.Pending[0].Path != name {
		t.Fatalf("literal path was not preserved: %+v, %v", plan, err)
	}
	f.write(name, "SELECT 3;")
	modified := f.commit("modified")
	_, err = Build(context.Background(), f.dir, candidate, modified, directory)
	if err == nil || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), `\n`) {
		t.Fatalf("filename newline must be escaped in diagnostics: %v", err)
	}
}

func TestBuildRejectsSubmodules(t *testing.T) {
	f := newFixture(t, map[string]string{"db/migrations/1.sql": "SELECT 1;"})
	base := f.commit("base")
	f.git("update-index", "--add", "--cacheinfo", "160000,"+base+",db/migrations/vendor")
	f.git("commit", "--quiet", "-m", "add gitlink")
	_, err := Build(context.Background(), f.dir, base, "HEAD", migrationDir)
	if err == nil || !strings.Contains(err.Error(), "submodule") || !strings.Contains(err.Error(), "db/migrations/vendor") {
		t.Fatalf("expected submodule rejection, got %v", err)
	}
}

func TestBuildIgnoresReplacementObjectsAndInheritedRepository(t *testing.T) {
	f := newFixture(t, map[string]string{"db/migrations/1.sql": "SELECT 1;"})
	base := f.commit("base")
	f.write("db/migrations/2.sql", "SELECT 2;")
	candidate := f.commit("candidate")
	f.git("replace", base, candidate)
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "not-a-repository"))
	plan, err := Build(context.Background(), f.dir, base, candidate, migrationDir)
	if err != nil || len(plan.Base) != 1 || len(plan.Pending) != 1 {
		t.Fatalf("environment or replacement refs changed the plan: %+v, %v", plan, err)
	}
}

func TestBuildRejectsEscapingDirectoriesAndCancellation(t *testing.T) {
	for _, directory := range []string{"", ".", "..", "../db", "/db", "db/../migrations", "db//migrations", "db\\migrations", "db/"} {
		if _, err := Build(context.Background(), "unused", "HEAD", "HEAD", directory); err == nil {
			t.Errorf("accepted invalid migration directory %q", directory)
		}
	}
	for _, name := range []string{"db/migrations/..\\outside/1.sql", "db/migrations/../1.sql", "db/migrations//1.sql"} {
		if canonicalPath(name) {
			t.Errorf("accepted escaping or ambiguous input path %q", name)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Build(ctx, t.TempDir(), "HEAD", "HEAD", migrationDir); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation was not preserved: %v", err)
	}
}

func TestGitOutputIsBoundedEvenThroughIOCopy(t *testing.T) {
	output := &boundedOutput{}
	input := io.LimitReader(strings.NewReader(strings.Repeat("x", maxGitOutput+1)), maxGitOutput+1)
	_, err := io.Copy(output, input)
	if err == nil || !output.exceeded || output.data.Len() > maxGitOutput {
		t.Fatal("Git output escaped its size limit")
	}
}

func TestSnapshotStaysPinnedAndReadsRawBlobs(t *testing.T) {
	f := newFixture(t, map[string]string{"inputs/seed.sql": "SELECT 1;", ".gitattributes": "*.sql filter=blocked\n"})
	base := f.commit("base")
	source, err := Open(context.Background(), f.dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	f.write("inputs/seed.sql", "SELECT 2;")
	f.commit("advance branch")
	f.git("config", "filter.blocked.smudge", "false")
	f.git("config", "filter.blocked.required", "true")
	data, err := source.Read(context.Background(), "inputs/seed.sql")
	if err != nil || string(data) != "SELECT 1;" || source.CommitID() != base {
		t.Fatalf("snapshot must retain the original unfiltered blob: %v", err)
	}
	if _, err := source.ReadLimit(context.Background(), "inputs/seed.sql", 2); err == nil {
		t.Fatal("blob size limit must be enforced while reading")
	}
}

type fixture struct {
	t   *testing.T
	dir string
}

func newFixture(t *testing.T, files map[string]string) fixture {
	t.Helper()
	f := fixture{t: t, dir: t.TempDir()}
	f.git("init", "--quiet", "--initial-branch=main")
	f.git("config", "core.filemode", "true")
	for name, contents := range files {
		f.write(name, contents)
	}
	return f
}

func (f fixture) write(name, contents string) {
	f.t.Helper()
	file := filepath.Join(f.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(contents), 0644); err != nil {
		f.t.Fatal(err)
	}
}

func (f fixture) remove(name string) {
	f.t.Helper()
	if err := os.RemoveAll(filepath.Join(f.dir, filepath.FromSlash(name))); err != nil {
		f.t.Fatal(err)
	}
}

func (f fixture) commit(message string) string {
	f.t.Helper()
	f.git("add", "--all")
	f.git("commit", "--quiet", "-m", message)
	return f.git("rev-parse", "HEAD")
}

func (f fixture) git(args ...string) string {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", f.dir, "-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(gitEnvironment(), "GIT_AUTHOR_NAME=migcheck-test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=migcheck-test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
	output, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("fixture Git command failed: %v\n%s", err, output)
	}
	return strings.TrimSpace(string(output))
}
