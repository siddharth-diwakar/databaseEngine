package gitplan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

const maxGitOutput = 32 << 20

type repository struct{ dir string }

func (r repository) command(ctx context.Context, args ...string) ([]byte, error) {
	return r.commandLimit(ctx, maxGitOutput, args...)
}

func (r repository) commandLimit(ctx context.Context, limit int, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.dir, "-c", "protocol.allow=never"}, args...)...)
	cmd.Env = gitEnvironment()
	output := &boundedOutput{limit: limit}
	cmd.Stdout = output
	cmd.Stderr = io.Discard // Avoid echoing repository-controlled diagnostics.
	err := cmd.Run()
	if output.exceeded {
		return nil, fmt.Errorf("Git output exceeded the %d-byte input limit", limit)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return output.data.Bytes(), err
}

// Repository selection and object interpretation must not depend on inherited
// GIT_DIR, replacement objects, global configuration, or automatic lazy fetches.
func gitEnvironment() []string {
	var env []string
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GIT_") {
			env = append(env, value)
		}
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
}

type boundedOutput struct {
	data     bytes.Buffer
	exceeded bool
	limit    int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	limit := b.limit
	if limit == 0 {
		limit = maxGitOutput
	}
	if len(p) > limit-b.data.Len() {
		b.exceeded = true
		return 0, errors.New("Git output limit exceeded")
	}
	return b.data.Write(p)
}

func (r repository) resolve(ctx context.Context, revision, role string) (string, error) {
	if revision == "" {
		return "", fmt.Errorf("%s revision is required", role)
	}
	data, err := r.command(ctx, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve %s revision %q: %w", role, revision, err)
	}
	commit := strings.TrimSpace(string(data))
	if !validOID(commit) {
		return "", fmt.Errorf("%s revision did not resolve to one commit ID", role)
	}
	return commit, nil
}

func validOID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
