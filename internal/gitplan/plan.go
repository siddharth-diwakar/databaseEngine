// Package gitplan validates append-only SQL migrations from immutable Git trees.
// It never checks out revisions, reads SQL from the worktree, or executes SQL.
package gitplan

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Migration identifies the exact committed input for a later SQL runner.
type Migration struct {
	Path    string
	Version uint64
	BlobOID string
	Mode    string
}

// Plan records resolved commits and numerically ordered migrations. An empty
// Pending slice denotes a SKIP plan only when Build returns no error.
type Plan struct {
	BaseCommit      string
	CandidateCommit string
	Base            []Migration
	Pending         []Migration
}

// Build inspects both revisions using a canonical repository-relative directory.
// Only new versions above the highest base version are eligible. Historical
// paths, contents, and file modes must remain unchanged. No ancestry is assumed.
func Build(parent context.Context, repoDir, base, candidate, migrationsDir string) (Plan, error) {
	if !canonicalPath(migrationsDir) {
		return Plan{}, errors.New("migration directory must be a canonical repository-relative path")
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	r := repository{dir: repoDir}
	baseCommit, err := r.resolve(ctx, base, "base")
	if err != nil {
		return Plan{}, err
	}
	candidateCommit, err := r.resolve(ctx, candidate, "candidate")
	if err != nil {
		return Plan{}, err
	}
	baseFiles, err := r.migrations(ctx, baseCommit, migrationsDir)
	if err != nil {
		return Plan{}, fmt.Errorf("base migrations: %w", err)
	}
	candidateFiles, err := r.migrations(ctx, candidateCommit, migrationsDir)
	if err != nil {
		return Plan{}, fmt.Errorf("candidate migrations: %w", err)
	}
	candidatePaths := make(map[string]Migration, len(candidateFiles))
	for _, file := range candidateFiles {
		candidatePaths[file.Path] = file
	}
	basePaths := make(map[string]bool, len(baseFiles))
	for _, file := range baseFiles {
		basePaths[file.Path] = true
		next, ok := candidatePaths[file.Path]
		if !ok {
			return Plan{}, fmt.Errorf("historical migration %q was deleted or renamed", file.Path)
		}
		if next.BlobOID != file.BlobOID || next.Mode != file.Mode {
			return Plan{}, fmt.Errorf("historical migration %q was modified", file.Path)
		}
	}
	plan := Plan{BaseCommit: baseCommit, CandidateCommit: candidateCommit, Base: baseFiles}
	for _, file := range candidateFiles {
		if basePaths[file.Path] {
			continue
		}
		if len(baseFiles) != 0 && file.Version <= baseFiles[len(baseFiles)-1].Version {
			return Plan{}, fmt.Errorf("migration %q inserts version %d before the end of the base history", file.Path, file.Version)
		}
		plan.Pending = append(plan.Pending, file)
	}
	return plan, nil
}

type treeEntry struct {
	mode, kind, oid, name string
}

func (r repository) migrations(ctx context.Context, commit, directory string) ([]Migration, error) {
	snapshot, err := r.snapshot(ctx, commit)
	if err != nil {
		return nil, err
	}
	selected, err := snapshot.Files(directory)
	if err != nil {
		return nil, err
	}
	var files []Migration
	versions := make(map[uint64]string)
	for _, entry := range selected {
		if !strings.EqualFold(path.Ext(entry.Path), ".sql") {
			continue
		}
		name := path.Base(entry.Path)
		prefix := 0
		for prefix < len(name) && name[prefix] >= '0' && name[prefix] <= '9' {
			prefix++
		}
		version, err := strconv.ParseUint(name[:prefix], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("migration %q must start with an unsigned 64-bit numeric version", entry.Path)
		}
		if previous, exists := versions[version]; exists {
			return nil, fmt.Errorf("duplicate migration version %d in %q and %q", version, previous, entry.Path)
		}
		versions[version] = entry.Path
		files = append(files, Migration{Path: entry.Path, Version: version, BlobOID: entry.BlobOID, Mode: entry.Mode})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Version < files[j].Version })
	return files, nil
}

func canonicalPath(name string) bool {
	return name != "" && name != "." && name != ".." && !path.IsAbs(name) &&
		path.Clean(name) == name && !strings.HasPrefix(name, "../") && !strings.ContainsAny(name, "\\\x00")
}

func supportedEntry(entry treeEntry) error {
	switch entry.mode {
	case "040000", "100644", "100755":
		return nil
	case "120000":
		return fmt.Errorf("symbolic link %q is not a supported repository input", entry.name)
	case "160000":
		return fmt.Errorf("submodule %q is not a supported repository input", entry.name)
	default:
		return fmt.Errorf("unsupported file mode for %q", entry.name)
	}
}
