// Package sqlparse prepares migration statements using PostgreSQL 17 grammar.
// SQL is retained for execution; diagnostics and default serialization omit it.
package sqlparse

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	pgparser "github.com/pganalyze/pg_query_go/v6/parser"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	MaxFileBytes  = 1 << 20
	MaxStatements = 1024
	directive     = "migcheck: no-transaction"
)

// Serialize calls because the underlying C parser redirects process stderr.
var parserMu sync.Mutex

type Migration struct {
	Path          string
	BlobOID       string
	ParserVersion int32
	Transactional bool
	Statements    []Statement
}

type Statement struct {
	File    string
	Ordinal int
	Offset  int // Byte offset into the original file.
	Length  int
	sql     string
}

func (s Statement) SQL() string      { return s.sql }
func (s Statement) String() string   { return fmt.Sprintf("%q statement %d", s.File, s.Ordinal) }
func (s Statement) GoString() string { return s.String() }

// Error contains only static diagnostics and input locations. Statement zero
// means unknown; syntax errors retain the parser's one-based character position.
type Error struct {
	File      string
	Statement int
	Character int
	Code      string
	Reason    string
}

func (e *Error) Error() string {
	where := fmt.Sprintf("%q", e.File)
	if e.Statement > 0 {
		where += fmt.Sprintf(" statement %d", e.Statement)
	}
	if e.Character > 0 {
		where += fmt.Sprintf(" at character %d", e.Character)
	}
	return where + ": " + e.Reason
}

// Parse preserves parser-provided byte spans, including comments and original
// spelling. It performs syntax and runner-contract checks without deparsing SQL.
func Parse(file string, data []byte) (Migration, error) {
	fail := func(code, reason string, ordinal int) error {
		return &Error{File: file, Statement: ordinal, Code: code, Reason: reason}
	}
	if len(data) > MaxFileBytes {
		return Migration{}, fail("SQL_FILE_TOO_LARGE", "migration exceeds the 1 MiB input limit", 0)
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return Migration{}, fail("SQL_ENCODING_INVALID", "migration must be UTF-8 without NUL bytes", 0)
	}
	input := string(data)
	parserMu.Lock()
	defer parserMu.Unlock()
	scan, err := pgquery.Scan(input)
	if err != nil {
		return Migration{}, syntaxError(file, err)
	}
	first, _, _ := strings.Cut(input, "\n")
	noTransaction := false
	for _, token := range scan.Tokens {
		start, end := int(token.Start), int(token.End)
		if start < 0 || end < start || end > len(input) {
			return Migration{}, fail("SQL_PARSER_BOUNDARY_INVALID", "parser returned an invalid token boundary", 0)
		}
		if token.Token == pgquery.Token_ASCII_92 {
			return Migration{}, &Error{File: file, Character: utf8.RuneCountInString(input[:start]) + 1,
				Code: "SQL_CLIENT_COMMAND_UNSUPPORTED", Reason: "client meta-commands and includes are unsupported"}
		}
		if token.Token != pgquery.Token_SQL_COMMENT {
			continue
		}
		comment := strings.TrimSpace(strings.TrimPrefix(input[start:end], "--"))
		if !strings.HasPrefix(comment, "migcheck:") {
			continue
		}
		firstComment := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(first), "--"))
		if comment != directive || firstComment != directive || strings.Contains(input[:start], "\n") {
			return Migration{}, fail("SQL_DIRECTIVE_INVALID", "only the first-line no-transaction directive is supported", 0)
		}
		noTransaction = true
	}
	tree, err := pgquery.Parse(input)
	if err != nil {
		return Migration{}, syntaxError(file, err)
	}
	if tree.Version/10000 != 17 {
		return Migration{}, fail("SQL_PARSER_VERSION_UNSUPPORTED", "PostgreSQL 17 parser grammar is required", 0)
	}
	if len(tree.Stmts) == 0 || len(tree.Stmts) > MaxStatements {
		return Migration{}, fail("SQL_STATEMENT_COUNT_INVALID", "migration requires between 1 and 1024 statements", 0)
	}
	if noTransaction && len(tree.Stmts) != 1 {
		return Migration{}, fail("SQL_STANDALONE_COUNT_INVALID", "no-transaction requires exactly one standalone statement", 0)
	}
	migration := Migration{Path: file, ParserVersion: tree.Version, Transactional: !noTransaction}
	for i, raw := range tree.Stmts {
		ordinal := i + 1
		if raw.Stmt == nil {
			return Migration{}, fail("SQL_PARSER_BOUNDARY_INVALID", "parser returned an empty statement", ordinal)
		}
		if code, reason := unsupported(raw.Stmt.ProtoReflect()); code != "" {
			return Migration{}, fail(code, reason, ordinal)
		}
		start, end := int(raw.StmtLocation), len(input)
		if raw.StmtLen != 0 {
			end = start + int(raw.StmtLen)
		}
		if start < 0 || end <= start || end > len(input) {
			return Migration{}, fail("SQL_PARSER_BOUNDARY_INVALID", "parser returned an invalid statement boundary", ordinal)
		}
		migration.Statements = append(migration.Statements, Statement{
			File: file, Ordinal: ordinal, Offset: start, Length: end - start, sql: input[start:end],
		})
	}
	return migration, nil
}

// Inspect structured SQL bodies too, while leaving quoted function-body text
// opaque. A PL/pgSQL BEGIN block is not a SQL transaction-control command.
func unsupported(message protoreflect.Message) (code, reason string) {
	switch node := message.Interface().(type) {
	case *pgquery.TransactionStmt:
		return "SQL_TRANSACTION_CONTROL_UNSUPPORTED", "explicit transaction control is unsupported"
	case *pgquery.VariableSetStmt:
		if transactionSetting(node) {
			return "SQL_TRANSACTION_CONTROL_UNSUPPORTED", "explicit transaction control is unsupported"
		}
	case *pgquery.CopyStmt:
		return "SQL_COPY_UNSUPPORTED", "COPY input, output, files, and programs are unsupported"
	}
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		switch {
		case field.IsMap():
			if field.MapValue().Kind() == protoreflect.MessageKind {
				value.Map().Range(func(_ protoreflect.MapKey, item protoreflect.Value) bool {
					code, reason = unsupported(item.Message())
					return code == ""
				})
			}
		case field.IsList():
			items := value.List()
			for i := 0; i < items.Len() && code == ""; i++ {
				code, reason = unsupported(items.Get(i).Message())
			}
		default:
			code, reason = unsupported(value.Message())
		}
		return code == ""
	})
	return code, reason
}

func syntaxError(file string, err error) error {
	result := &Error{File: file, Code: "SQL_SYNTAX_INVALID", Reason: "invalid PostgreSQL SQL"}
	var parseError *pgparser.Error
	if errors.As(err, &parseError) && parseError.Cursorpos > 0 {
		result.Character = parseError.Cursorpos
	}
	return result
}

func transactionSetting(setting *pgquery.VariableSetStmt) bool {
	if setting == nil {
		return false
	}
	switch strings.ToLower(setting.Name) {
	case "transaction", "transaction snapshot", "session characteristics",
		"transaction_isolation", "transaction_read_only", "transaction_deferrable",
		"default_transaction_isolation", "default_transaction_read_only", "default_transaction_deferrable":
		return true
	}
	return false
}
