// Package config loads versioned rehearsal settings from the reviewed base commit.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const FileName = ".migcheck.yml"
const maxConfigBytes = 64 << 10

type Config struct {
	Version       int           `yaml:"version"`
	Database      Database      `yaml:"database"`
	Workload      Workload      `yaml:"workload"`
	Compatibility Compatibility `yaml:"compatibility"`
	Policy        Policy        `yaml:"policy"`
}

type Database struct {
	Major      int    `yaml:"major"`
	Migrations string `yaml:"migrations"`
	Seed       string `yaml:"seed"`
}

type Workload struct {
	Seed                   int64   `yaml:"seed"`
	RatePerSecond          int64   `yaml:"rate_per_second"`
	Workers                int64   `yaml:"workers"`
	QueueCapacity          int64   `yaml:"queue_capacity"`
	MaxAccountID           int64   `yaml:"max_account_id"`
	WarmupSeconds          int64   `yaml:"warmup_seconds"`
	WindowSeconds          int64   `yaml:"window_seconds"`
	MigrationOffsetSeconds int64   `yaml:"migration_offset_seconds"`
	Repeats                int64   `yaml:"repeats"`
	Queries                []Query `yaml:"queries"`
}

type Query struct {
	ID     string `yaml:"id"`
	File   string `yaml:"file"`
	Weight int    `yaml:"weight"`
}

type Compatibility struct {
	Probes string `yaml:"probes"`
}

type Policy struct {
	MaxAppLockWaitMS            int64   `yaml:"max_app_lock_wait_ms"`
	MigrationLockTimeoutMS      int64   `yaml:"migration_lock_timeout_ms"`
	MigrationStatementTimeoutMS int64   `yaml:"migration_statement_timeout_ms"`
	RequestTimeoutMS            int64   `yaml:"request_timeout_ms"`
	P99WarningRatio             float64 `yaml:"p99_warning_ratio"`
	P99WarningDeltaMS           int64   `yaml:"p99_warning_delta_ms"`
	MinSamplesPerQuery          int64   `yaml:"min_samples_per_query"`
}

// Parse requires one complete document. No values are implicitly defaulted and
// diagnostics identify fields without echoing scalar contents or raw YAML.
func Parse(data []byte) (Config, error) {
	if len(data) > maxConfigBytes {
		return Config{}, errors.New("configuration exceeds the 64 KiB limit")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil || len(document.Content) != 1 {
		return Config{}, errors.New("configuration must contain a valid YAML document")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return Config{}, errors.New("configuration must contain exactly one YAML document")
	}
	if err := checkShape(document.Content[0], reflect.TypeFor[Config](), ""); err != nil {
		return Config{}, err
	}
	var config Config
	if err := document.Decode(&config); err != nil {
		return Config{}, errors.New("configuration contains a value outside its field's supported range")
	}
	if err := config.validate(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func checkShape(node *yaml.Node, schema reflect.Type, name string) error {
	if node.Kind == yaml.AliasNode || node.Anchor != "" {
		return fmt.Errorf("field %q cannot use YAML anchors or aliases", name)
	}
	switch schema.Kind() {
	case reflect.Struct:
		if node.Kind != yaml.MappingNode || node.Tag != "!!map" {
			return fmt.Errorf("field %q must be a mapping", name)
		}
		fields := make(map[string]reflect.Type)
		for i := range schema.NumField() {
			field := schema.Field(i)
			fields[field.Tag.Get("yaml")] = field.Type
		}
		seen := make(map[string]bool)
		for i := 0; i < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			field := key.Value
			fullName := strings.TrimPrefix(name+"."+field, ".")
			kind, ok := fields[field]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" || !ok {
				return fmt.Errorf("unknown configuration field %q", fullName)
			}
			if seen[field] {
				return fmt.Errorf("duplicate configuration field %q", fullName)
			}
			seen[field] = true
			if err := checkShape(value, kind, fullName); err != nil {
				return err
			}
		}
		for i := range schema.NumField() {
			field := schema.Field(i).Tag.Get("yaml")
			if !seen[field] {
				return fmt.Errorf("required configuration field %q is missing", strings.TrimPrefix(name+"."+field, "."))
			}
		}
	case reflect.Slice:
		if node.Kind != yaml.SequenceNode || node.Tag != "!!seq" {
			return fmt.Errorf("field %q must be a sequence", name)
		}
		for i, value := range node.Content {
			if err := checkShape(value, schema.Elem(), fmt.Sprintf("%s[%d]", name, i)); err != nil {
				return err
			}
		}
	default:
		tag := "!!int"
		if schema.Kind() == reflect.String {
			tag = "!!str"
		}
		valid := node.Tag == tag || (schema.Kind() == reflect.Float64 && node.Tag == "!!float")
		if node.Kind != yaml.ScalarNode || !valid {
			return fmt.Errorf("field %q has an incorrect value type", name)
		}
	}
	return nil
}

func (c Config) validate() error {
	if c.Version != 1 || c.Database.Major != 17 {
		return errors.New("configuration requires version 1 and database.major 17")
	}
	for _, field := range []struct {
		name  string
		value int64
		unit  time.Duration
	}{
		{"workload.warmup_seconds", c.Workload.WarmupSeconds, time.Second},
		{"workload.window_seconds", c.Workload.WindowSeconds, time.Second},
		{"policy.max_app_lock_wait_ms", c.Policy.MaxAppLockWaitMS, time.Millisecond},
		{"policy.migration_lock_timeout_ms", c.Policy.MigrationLockTimeoutMS, time.Millisecond},
		{"policy.migration_statement_timeout_ms", c.Policy.MigrationStatementTimeoutMS, time.Millisecond},
		{"policy.request_timeout_ms", c.Policy.RequestTimeoutMS, time.Millisecond},
		{"policy.p99_warning_delta_ms", c.Policy.P99WarningDeltaMS, time.Millisecond},
		{"workload.rate_per_second", c.Workload.RatePerSecond, 1},
		{"workload.workers", c.Workload.Workers, 1},
		{"workload.queue_capacity", c.Workload.QueueCapacity, 1},
		{"workload.max_account_id", c.Workload.MaxAccountID, 1},
		{"workload.repeats", c.Workload.Repeats, 1},
		{"policy.min_samples_per_query", c.Policy.MinSamplesPerQuery, 1},
	} {
		if field.value <= 0 || field.value > math.MaxInt64/int64(field.unit) {
			return fmt.Errorf("field %q must be positive and within its supported range", field.name)
		}
	}
	if c.Workload.MigrationOffsetSeconds < 0 || c.Workload.MigrationOffsetSeconds >= c.Workload.WindowSeconds {
		return errors.New("workload.migration_offset_seconds must be within the measurement window")
	}
	if c.Workload.WarmupSeconds > math.MaxInt64/int64(time.Second)-c.Workload.WindowSeconds ||
		c.Workload.RatePerSecond > math.MaxInt64/c.Workload.WindowSeconds {
		return errors.New("workload duration or scheduled request count exceeds its supported range")
	}
	if c.Policy.MigrationLockTimeoutMS >= c.Policy.MigrationStatementTimeoutMS {
		return errors.New("policy.migration_lock_timeout_ms must be below migration_statement_timeout_ms")
	}
	if math.IsNaN(c.Policy.P99WarningRatio) || math.IsInf(c.Policy.P99WarningRatio, 0) || c.Policy.P99WarningRatio < 1 {
		return errors.New("policy.p99_warning_ratio must be finite and at least 1")
	}
	seen := make(map[string]bool)
	weight := 0
	for i, query := range c.Workload.Queries {
		if strings.TrimSpace(query.ID) == "" || seen[query.ID] || query.Weight < 1 || query.Weight > 100 {
			return fmt.Errorf("workload.queries[%d] requires a distinct nonempty ID and weight from 1 to 100", i)
		}
		seen[query.ID] = true
		weight += query.Weight
	}
	if weight != 100 {
		return errors.New("workload.queries weights must sum to 100")
	}
	return nil
}
