package sqlparse

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

func TestPostgresStatementBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		count     int
	}{
		{"quoted semicolons", `SELECT 'a;b', E'escaped\'quote;', "semi;column"; SELECT 2;`, 2},
		{"nested comments", "/* outer ; /* inner ; */ end */ SELECT 1; -- ;\nSELECT 2;", 2},
		{"dollar function", `CREATE FUNCTION f() RETURNS integer LANGUAGE plpgsql AS $body$ BEGIN RETURN 1; END; $body$; SELECT f();`, 2},
		{"SQL function body", `CREATE FUNCTION f() RETURNS integer LANGUAGE SQL BEGIN ATOMIC SELECT 1; SELECT 2; END; SELECT f();`, 2},
		{"unicode byte offsets", "SELECT '奖励;';\nSELECT 'café';", 2},
		{"empty separators", ";; SELECT 1;;; SELECT 2;; -- trailing", 2},
		{"meta-command text in strings", "SELECT E'\\\\include file.sql', '-- migcheck: no-transaction'; -- ordinary comment\n", 1},
		{"PG17 MERGE RETURNING", "MERGE INTO accounts a USING incoming i ON a.id = i.id WHEN MATCHED THEN UPDATE SET balance = i.balance RETURNING a.id;", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			migration, err := Parse("0001_example.sql", []byte(tc.sql))
			if err != nil {
				t.Fatal(err)
			}
			if !migration.Transactional || migration.ParserVersion/10000 != 17 || len(migration.Statements) != tc.count {
				t.Fatalf("unexpected parser metadata: %+v", migration)
			}
			for i, statement := range migration.Statements {
				if statement.File != migration.Path || statement.Ordinal != i+1 || statement.SQL() != tc.sql[statement.Offset:statement.Offset+statement.Length] {
					t.Fatal("statement identity or source span changed")
				}
				// Every retained span must independently be exactly one server statement.
				tree, err := pgquery.Parse(statement.SQL())
				if err != nil || len(tree.Stmts) != 1 {
					t.Fatalf("invalid isolated statement %d: %v", statement.Ordinal, err)
				}
			}
		})
	}
}

func TestStandaloneDirective(t *testing.T) {
	for _, prefix := range []string{"-- migcheck: no-transaction\n", "  -- migcheck: no-transaction\r\n"} {
		migration, err := Parse("0002_index.sql", []byte(prefix+"CREATE INDEX CONCURRENTLY idx ON accounts(id);"))
		if err != nil || migration.Transactional || len(migration.Statements) != 1 {
			t.Fatalf("standalone index directive failed: %v", err)
		}
	}
	// PostgreSQL reports transaction-incompatible commands during execution;
	// valid SQL is preserved for that migration-failure evidence.
	migration, err := Parse("0002_index.sql", []byte("CREATE INDEX CONCURRENTLY idx ON accounts(id);"))
	if err != nil || !migration.Transactional {
		t.Fatalf("ordinary files must retain their transaction wrapper: %v", err)
	}
	for _, sql := range []string{
		"-- migcheck: no-transaction\nSELECT 1; SELECT 2;",
		"\n-- migcheck: no-transaction\nSELECT 1;",
		"SELECT 1; -- migcheck: no-transaction\n",
		"-- migcheck: no-transaction\n-- migcheck: no-transaction\nSELECT 1;",
		"-- migcheck: no-transacton\nSELECT 1;",
	} {
		if _, err := Parse("0002_index.sql", []byte(sql)); err == nil {
			t.Fatal("invalid or misplaced directive was accepted")
		}
	}
}

func TestRejectsTransactionControlAndCopy(t *testing.T) {
	for _, sql := range []string{
		"BEGIN", "START TRANSACTION", "COMMIT", "END", "ABORT", "ROLLBACK", "SAVEPOINT s", "RELEASE SAVEPOINT s", "ROLLBACK TO SAVEPOINT s",
		"PREPARE TRANSACTION 'x'", "COMMIT PREPARED 'x'", "ROLLBACK PREPARED 'x'",
		"SET TRANSACTION ISOLATION LEVEL SERIALIZABLE", "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY",
		"SET TRANSACTION SNAPSHOT 'x'", "SET transaction_isolation = 'serializable'",
	} {
		_, err := Parse("0003_transaction.sql", []byte("SELECT 1; "+sql+";"))
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "SQL_TRANSACTION_CONTROL_UNSUPPORTED" || problem.Statement != 2 {
			t.Errorf("expected transaction rejection with statement ordinal, got %v", err)
		}
	}
	for _, sql := range []string{"COPY accounts FROM STDIN", "COPY accounts TO STDOUT", "COPY accounts FROM '/seed.sql'", "COPY accounts TO PROGRAM 'true'"} {
		_, err := Parse("0004_copy.sql", []byte(sql))
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "SQL_COPY_UNSUPPORTED" || problem.Statement != 1 {
			t.Fatalf("expected unsupported COPY diagnostic, got %v", err)
		}
	}
}

func TestRejectsTransactionControlInSQLFunctionBody(t *testing.T) {
	_, err := Parse("0004_nested.sql", []byte("CREATE FUNCTION f() RETURNS integer LANGUAGE SQL BEGIN ATOMIC COMMIT; SELECT 1; END;"))
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "SQL_TRANSACTION_CONTROL_UNSUPPORTED" || problem.Statement != 1 {
		t.Fatalf("explicit transaction control inside a parsed SQL body must be rejected: %v", err)
	}
}

func TestRejectsClientCommandsAndInvalidInput(t *testing.T) {
	for _, sql := range []string{`\i other.sql`, `\include other.sql`, "SELECT 1;\n\\gexec", "SELECT 'sensitive-sentinel' +;", "SELECT 1;\x00COMMIT", string([]byte{0xff}), "-- comments only", ";;;"} {
		_, err := Parse("0005_bad\nname.sql", []byte(sql))
		if err == nil || strings.Contains(err.Error(), "sensitive-sentinel") || strings.Contains(err.Error(), "\n") {
			t.Fatalf("invalid input must produce a sanitized file diagnostic: %v", err)
		}
	}
	_, err := Parse("0005_bad.sql", []byte("SELECT 1; SELECT FROM;"))
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "SQL_SYNTAX_INVALID" || problem.Character == 0 || problem.Statement != 0 {
		t.Fatalf("syntax location must remain precise without guessing an ordinal: %v", err)
	}
	for _, sql := range []string{strings.Repeat("x", MaxFileBytes+1), strings.Repeat("SELECT 1;", MaxStatements+1)} {
		if _, err := Parse("0006_large.sql", []byte(sql)); err == nil {
			t.Fatal("oversized migration was accepted")
		}
	}
}

func TestSQLIsExcludedFromDefaultDiagnostics(t *testing.T) {
	migration, err := Parse("0007_values.sql", []byte("SELECT 'sensitive-sentinel';"))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(migration)
	if err != nil {
		t.Fatal(err)
	}
	for _, rendered := range []string{string(encoded), fmt.Sprintf("%+v", migration), fmt.Sprintf("%#v", migration), fmt.Sprint(migration.Statements[0])} {
		if strings.Contains(rendered, "sensitive-sentinel") {
			t.Fatal("raw SQL leaked through default formatting or JSON")
		}
	}
}

func TestConcurrentParsing(t *testing.T) {
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if migration, err := Parse("0008_parallel.sql", []byte("SELECT 'a;b'; SELECT 2;")); err != nil || len(migration.Statements) != 2 {
				t.Errorf("concurrent parse failed: %v", err)
			}
		}()
	}
	workers.Wait()
}
