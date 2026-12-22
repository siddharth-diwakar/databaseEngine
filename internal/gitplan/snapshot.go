package gitplan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// File identifies a regular file in an immutable commit.
type File struct {
	Path, BlobOID, Mode string
}

// Snapshot holds committed metadata without consulting or changing the worktree.
type Snapshot struct {
	repo    repository
	commit  string
	entries map[string]treeEntry
	ordered []treeEntry
}

func Open(parent context.Context, repoDir, revision string) (*Snapshot, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	r := repository{dir: repoDir}
	commit, err := r.resolve(ctx, revision, "input")
	if err != nil {
		return nil, err
	}
	return r.snapshot(ctx, commit)
}

func (s *Snapshot) CommitID() string { return s.commit }

func (r repository) snapshot(ctx context.Context, commit string) (*Snapshot, error) {
	data, err := r.command(ctx, "ls-tree", "-r", "-t", "-z", "--full-tree", commit)
	if err != nil {
		return nil, fmt.Errorf("read committed tree: %w", err)
	}
	s := &Snapshot{repo: r, commit: commit, entries: make(map[string]treeEntry)}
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
		s.entries[entry.name] = entry
		s.ordered = append(s.ordered, entry)
	}
	return s, nil
}

func (s *Snapshot) entry(name string) (treeEntry, error) {
	if !canonicalPath(name) {
		return treeEntry{}, fmt.Errorf("input %q is not a canonical repository-relative path", name)
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		component := strings.Join(parts[:i+1], "/")
		entry, ok := s.entries[component]
		if !ok {
			return treeEntry{}, fmt.Errorf("input path %q is missing", component)
		}
		if err := supportedEntry(entry); err != nil {
			return treeEntry{}, err
		}
		if i == len(parts)-1 {
			return entry, nil
		}
		if entry.kind != "tree" {
			return treeEntry{}, fmt.Errorf("input path %q is not a directory", component)
		}
	}
	return treeEntry{}, errors.New("invalid input path")
}

func (s *Snapshot) File(name string) (File, error) {
	entry, err := s.entry(name)
	if err != nil {
		return File{}, err
	}
	if entry.kind != "blob" {
		return File{}, fmt.Errorf("input %q is not a regular file", name)
	}
	return File{Path: name, BlobOID: entry.oid, Mode: entry.mode}, nil
}

// Files returns regular descendants, rejecting symlinks and submodules anywhere
// in the selected directory, including entries that are not SQL files.
func (s *Snapshot) Files(directory string) ([]File, error) {
	entry, err := s.entry(directory)
	if err != nil {
		return nil, err
	}
	if entry.kind != "tree" {
		return nil, fmt.Errorf("input %q is not a directory", directory)
	}
	var files []File
	for _, entry := range s.ordered {
		if !strings.HasPrefix(entry.name, directory+"/") {
			continue
		}
		if !canonicalPath(entry.name) {
			return nil, fmt.Errorf("input %q is not a canonical repository-relative path", entry.name)
		}
		if err := supportedEntry(entry); err != nil {
			return nil, err
		}
		if entry.kind == "blob" {
			files = append(files, File{Path: entry.name, BlobOID: entry.oid, Mode: entry.mode})
		}
	}
	return files, nil
}

// Read returns the raw committed blob, without applying Git content filters.
func (s *Snapshot) Read(parent context.Context, name string) ([]byte, error) {
	return s.ReadLimit(parent, name, maxGitOutput)
}

// ReadLimit bounds blob output while reading, before allocating or parsing the
// full input. The caller may lower but cannot exceed the repository-wide limit.
func (s *Snapshot) ReadLimit(parent context.Context, name string, limit int) ([]byte, error) {
	if limit <= 0 || limit > maxGitOutput {
		return nil, errors.New("invalid committed input size limit")
	}
	file, err := s.File(name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	data, err := s.repo.commandLimit(ctx, limit, "cat-file", "blob", file.BlobOID)
	if err != nil {
		return nil, fmt.Errorf("read committed input %q: %w", name, err)
	}
	return data, nil
}
