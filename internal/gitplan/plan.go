// Package gitplan validates append-only SQL migrations from immutable Git trees.
// It never checks out revisions, reads SQL from the worktree, or executes SQL.
package gitplan

import (
	"bytes"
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
	// NUL-delimited names avoid Git quoting and preserve whitespace and newlines.
	// Include tree entries to validate every directory ancestor without following
	// symlinks, applying pathspec patterns, or consulting the checked-out files.
	data, err := r.command(ctx, "ls-tree", "-r", "-t", "-z", "--full-tree", commit)
	if err != nil {
		return nil, fmt.Errorf("read committed tree: %w", err)
	}
	entries := make(map[string]treeEntry)
	var selected []treeEntry
	for _, record := range bytes.Split(data, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		header, name, ok := bytes.Cut(record, []byte{'\t'})
		fields := strings.Fields(string(header))
		if !ok || len(fields) != 3 || !validOID(fields[2]) {
			return nil, errors.New("invalid Git tree record")
		}
		entry := treeEntry{mode: fields[0], kind: fields[1], oid: fields[2], name: string(name)}
		entries[entry.name] = entry
		if strings.HasPrefix(entry.name, directory+"/") {
			selected = append(selected, entry)
		}
	}
	parts := strings.Split(directory, "/")
	for i := range parts {
		name := strings.Join(parts[:i+1], "/")
		entry, ok := entries[name]
		if !ok {
			return nil, fmt.Errorf("migration directory component %q is missing", name)
		}
		if err := supportedEntry(entry); err != nil {
			return nil, err
		}
		if entry.kind != "tree" {
			return nil, fmt.Errorf("migration directory component %q is not a directory", name)
		}
	}
	var files []Migration
	versions := make(map[uint64]string)
	for _, entry := range selected {
		if !canonicalPath(entry.name) {
			return nil, fmt.Errorf("migration input %q is not a canonical repository-relative path", entry.name)
		}
		if err := supportedEntry(entry); err != nil {
			return nil, err
		}
		if entry.kind == "tree" || !strings.EqualFold(path.Ext(entry.name), ".sql") {
			continue
		}
		name := path.Base(entry.name)
		prefix := 0
		for prefix < len(name) && name[prefix] >= '0' && name[prefix] <= '9' {
			prefix++
		}
		version, err := strconv.ParseUint(name[:prefix], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("migration %q must start with an unsigned 64-bit numeric version", entry.name)
		}
		if previous, exists := versions[version]; exists {
			return nil, fmt.Errorf("duplicate migration version %d in %q and %q", version, previous, entry.name)
		}
		versions[version] = entry.name
		files = append(files, Migration{Path: entry.name, Version: version, BlobOID: entry.oid, Mode: entry.mode})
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
		return fmt.Errorf("symbolic link %q is not an eligible migration input", entry.name)
	case "160000":
		return fmt.Errorf("submodule %q is not an eligible migration input", entry.name)
	default:
		return fmt.Errorf("unsupported file mode for %q", entry.name)
	}
}
