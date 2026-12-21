package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestCommandDispatch(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		demoCode int
		want     int
		called   bool
	}{
		{[]string{"--help"}, 0, 0, false},
		{[]string{"-h"}, 0, 0, false},
		{nil, 0, 2, false},
		{[]string{"check"}, 0, 2, false},
		{[]string{"demo", "unknown"}, 0, 2, false},
		{[]string{"demo", "lock-queue", "extra"}, 0, 2, false},
		{[]string{"demo", "lock-queue"}, 0, 0, true},
		{[]string{"demo", "lock-queue"}, 1, 1, true},
		{[]string{"demo", "lock-queue"}, 2, 2, true},
	} {
		t.Run(fmt.Sprintf("%v/%d", tc.args, tc.demoCode), func(t *testing.T) {
			var out, errout bytes.Buffer
			called := false
			code := run(context.Background(), tc.args, &out, &errout, func(context.Context, io.Writer, io.Writer) int {
				called = true
				return tc.demoCode
			})
			if code != tc.want || called != tc.called {
				t.Fatalf("got exit=%d called=%t, want exit=%d called=%t", code, called, tc.want, tc.called)
			}
			if !called {
				message := out.String()
				if tc.want != 0 {
					message = errout.String()
				}
				if !strings.Contains(message, usage) {
					t.Fatal("expected usage on the correct output stream")
				}
			}
		})
	}
}

func TestDiagnosticRedactsDetails(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, "run cancelled"},
		{fmt.Errorf("wrapped: %w", context.DeadlineExceeded), "run exceeded its time budget"},
		{&pgconn.PgError{Code: "55P03", Message: "sensitive-sentinel"}, "database operation failed (SQLSTATE 55P03)"},
		{errors.New("sensitive-sentinel"), "required demo observations were not completed"},
	} {
		if got := diagnostic(tc.err); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
