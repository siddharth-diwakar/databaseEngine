package config

import (
	"bytes"
	_ "embed"
	"strings"
	"testing"
)

//go:embed testdata/valid.yml
var validYAML string

func TestParsePRDExampleAndZeroSeed(t *testing.T) {
	for _, seed := range []string{"42", "0", "-42"} {
		config, err := Parse([]byte(strings.Replace(validYAML, "seed: 42", "seed: "+seed, 1)))
		if err != nil || config.Version != 1 || config.Database.Major != 17 || len(config.Workload.Queries) != 2 {
			t.Fatalf("valid fixture rejected: %v", err)
		}
	}
	config, err := Parse([]byte(strings.Replace(validYAML, "migration_offset_seconds: 5", "migration_offset_seconds: 0", 1)))
	if err != nil || config.Workload.MigrationOffsetSeconds != 0 {
		t.Fatalf("migration may start at the window's beginning: %v", err)
	}
}

func TestParseRejectsInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct{ from, to, want string }{
		{"version: 1", "version: 2", "version 1"},
		{"major: 17", "major: 16", "major 17"},
		{"version: 1", "version: 1\nunknown: true", "unknown"},
		{"major: 17", "major: 17\n  port: 5432", "database.port"},
		{"version: 1", "version: 1\nversion: 1", "duplicate"},
		{"  seed: 42\n", "", "workload.seed"},
		{"major: 17", `major: "17"`, "database.major"},
		{"database:", "database: &db", "anchors"},
		{"warmup_seconds: 5", "warmup_seconds: 0", "warmup_seconds"},
		{"window_seconds: 30", "window_seconds: -1", "window_seconds"},
		{"workers: 8", "workers: 0", "workers"},
		{"queue_capacity: 100", "queue_capacity: 0", "queue_capacity"},
		{"repeats: 3", "repeats: 0", "repeats"},
		{"migration_offset_seconds: 5", "migration_offset_seconds: 30", "migration_offset_seconds"},
		{"migration_offset_seconds: 5", "migration_offset_seconds: -1", "migration_offset_seconds"},
		{"migration_lock_timeout_ms: 2000", "migration_lock_timeout_ms: 15000", "below"},
		{"request_timeout_ms: 3000", "request_timeout_ms: 0", "request_timeout_ms"},
		{"min_samples_per_query: 500", "min_samples_per_query: 0", "min_samples_per_query"},
		{"p99_warning_ratio: 1.5", "p99_warning_ratio: .nan", "finite"},
		{"p99_warning_ratio: 1.5", "p99_warning_ratio: .inf", "finite"},
		{"p99_warning_ratio: 1.5", "p99_warning_ratio: 0.5", "at least 1"},
		{"weight: 80", "weight: 79", "sum to 100"},
		{"weight: 80", "weight: 0", "weight"},
		{"id: redeem_points", "id: get_balance", "distinct"},
		{"window_seconds: 30", "window_seconds: null", "window_seconds"},
		{"warmup_seconds: 5", "warmup_seconds: 9223372036854775807", "warmup_seconds"},
		{"rate_per_second: 120", "rate_per_second: 9223372036854775807", "scheduled request count"},
		{"version: 1", "version: 1\n---\nversion: 1", "exactly one"},
	} {
		t.Run(tc.want+"/"+tc.to, func(t *testing.T) {
			_, err := Parse([]byte(strings.Replace(validYAML, tc.from, tc.to, 1)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestParseBoundsSizeAndRedactsScalarErrors(t *testing.T) {
	for _, content := range [][]byte{
		bytes.Repeat([]byte("x"), maxConfigBytes+1),
		[]byte(strings.Replace(validYAML, "major: 17", "major: sensitive-sentinel", 1)),
		[]byte(strings.Replace(validYAML, "seed: 42", "seed: 999999999999999999999999999999999999999999", 1)),
		[]byte("version: [sensitive-sentinel"),
	} {
		_, err := Parse(content)
		if err == nil || strings.Contains(err.Error(), "sensitive-sentinel") || strings.Contains(err.Error(), "999999999999") {
			t.Fatalf("invalid configuration must fail without echoing scalar contents: %v", err)
		}
	}
}
