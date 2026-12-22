package config

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"migcheck/internal/gitplan"
)

// Loaded retains the base settings and immutable identities of required inputs.
// Empty Probes is preserved for the eventual INCONCLUSIVE coverage finding.
type Loaded struct {
	Config  Config
	Source  *gitplan.Snapshot
	File    gitplan.File
	Seed    gitplan.File
	Queries []gitplan.File
	Probes  []gitplan.File
}

// Load uses only the supplied base revision. Candidate settings and dirty
// worktree files do not define the policy, fixture, or current application.
func Load(parent context.Context, repoDir, base string) (Loaded, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	source, err := gitplan.Open(ctx, repoDir, base)
	if err != nil {
		return Loaded{}, err
	}
	data, err := source.ReadLimit(ctx, FileName, maxConfigBytes)
	if err != nil {
		return Loaded{}, err
	}
	config, err := Parse(data)
	if err != nil {
		return Loaded{}, fmt.Errorf("%s: %w", FileName, err)
	}
	file, err := source.File(FileName)
	if err != nil {
		return Loaded{}, err
	}
	loaded := Loaded{Config: config, Source: source, File: file}
	if _, err := source.Files(config.Database.Migrations); err != nil {
		return Loaded{}, fmt.Errorf("database.migrations: %w", err)
	}
	if loaded.Seed, err = source.File(config.Database.Seed); err != nil {
		return Loaded{}, fmt.Errorf("database.seed: %w", err)
	}
	for i, query := range config.Workload.Queries {
		file, err := source.File(query.File)
		if err != nil {
			return Loaded{}, fmt.Errorf("workload.queries[%d].file: %w", i, err)
		}
		loaded.Queries = append(loaded.Queries, file)
	}
	probes, err := source.Files(config.Compatibility.Probes)
	if err != nil {
		return Loaded{}, fmt.Errorf("compatibility.probes: %w", err)
	}
	for _, file := range probes {
		if strings.EqualFold(path.Ext(file.Path), ".sql") {
			loaded.Probes = append(loaded.Probes, file)
		}
	}
	return loaded, ctx.Err()
}
