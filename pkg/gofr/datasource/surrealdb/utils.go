package surrealdb

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/surrealdb/surrealdb.go/pkg/models"
	"go.opentelemetry.io/otel/trace"
)

var rgx = regexp.MustCompile(`\s+`)

// Keywords an application may put in front of a name, which SurrealDB reads as part of the statement.
// Nothing after them leaves an empty name, which is rejected, as SurrealDB rejects it.
var (
	defineKeywords = regexp.MustCompile(`(?i)^(IF\s+NOT\s+EXISTS|OVERWRITE)(?:\s+|$)`)
	removeKeywords = regexp.MustCompile(`(?i)^(IF\s+EXISTS)(?:\s+|$)`)
)

// SurrealDB's identifier quotes: angle brackets (U+27E8 and U+27E9) and backticks.
const (
	identOpen  = "⟨"
	identClose = "⟩"
	backtick   = "`"
)

// bareIdent returns the name SurrealDB used when name was pasted into a statement unquoted: surrounding
// whitespace is dropped, and a name wrapped in SurrealDB's angle brackets or in backticks is unwrapped. Without
// this, quoting would turn those into different names. Whitespace inside the quotes is kept, as SurrealDB keeps it.
func bareIdent(name string) string {
	name = strings.TrimSpace(name)

	if len(name) >= len(identOpen)+len(identClose) && strings.HasPrefix(name, identOpen) && strings.HasSuffix(name, identClose) {
		return name[len(identOpen) : len(name)-len(identClose)]
	}

	if len(name) >= 2*len(backtick) && strings.HasPrefix(name, backtick) && strings.HasSuffix(name, backtick) {
		return name[len(backtick) : len(name)-len(backtick)]
	}

	return name
}

// nameStatement returns "<verb> `<name>`;", with the name quoted in backticks so SurrealDB reads it as one
// identifier, whatever characters or reserved words it contains. Keywords that keywords matches at the start of
// name stay outside the quotes. Names that cannot be quoted safely (empty, or holding a backtick, a backslash or a
// NUL byte) are rejected, because a backslash would escape the closing backtick.
func nameStatement(verb, name string, keywords *regexp.Regexp) (string, error) {
	name = strings.TrimSpace(name)

	if m := keywords.FindStringSubmatchIndex(name); m != nil {
		verb += " " + name[m[2]:m[3]]
		name = name[m[1]:]
	}

	name = bareIdent(name)

	if name == "" || strings.ContainsAny(name, "`\\\x00") {
		return "", fmt.Errorf("%w: %q", errInvalidIdentifier, name)
	}

	return verb + " `" + name + "`;", nil
}

// clean takes a string query as input and performs two operations to clean it up:
// 1. It replaces multiple consecutive whitespace characters with a single space.
// 2. It trims leading and trailing whitespace from the string.
// The cleaned-up query string is then returned.
func clean(query string) string {
	// Replace multiple consecutive whitespace characters with a single space
	query = rgx.ReplaceAllString(query, " ")

	// Trim leading and trailing whitespace from the string
	query = strings.TrimSpace(query)

	return query
}

type QueryLog struct {
	Query         string     `json:"query"`                // The query executed.
	OperationName string     `json:"operationName"`        // The operation name
	Duration      int64      `json:"duration"`             // Execution time in microseconds.
	Namespace     string     `json:"namespace"`            // The namespace of the query.
	Database      string     `json:"database"`             // The database the query was executed on.
	ID            any        `json:"id"`                   // The ID of the affected items.
	Data          any        `json:"data"`                 // The data affected or retrieved.
	Filter        any        `json:"filter,omitempty"`     // Optional filter applied to the query.
	Update        any        `json:"update,omitempty"`     // Optional update data for the query.
	Collection    string     `json:"collection,omitempty"` // Optional collection affected.\
	Span          trace.Span `json:"span,omitempty"`       // Optional tracing span associated with the query.
}

const defaultValue = "default"

// PrettyPrint outputs a formatted string representation of the QueryLog.
func (ql *QueryLog) PrettyPrint(writer io.Writer) {
	// Set default values for nil fields
	if ql.Filter == nil {
		ql.Filter = ""
	}

	if ql.ID == nil {
		ql.ID = ""
	}

	if ql.Update == nil {
		ql.Update = ""
	}

	if ql.Database == "" {
		ql.Database = defaultValue
	}

	if ql.Namespace == "" {
		ql.Namespace = defaultValue
	}

	// Format string with proper color codes and positioning
	fmt.Fprintf(writer, "\u001B[38;5;8m%-32s \u001B[38;5;206m%-6s\u001B[0m %8d\u001B[38;5;8mµs\u001B[0m %s:%s \u001B[38;5;8m%-32s\u001B[0m\n",
		clean(ql.OperationName),
		"SRLDB",
		ql.Duration,
		ql.Database,
		ql.Namespace,
		clean(ql.Query),
	)
}

func isAdministrativeOperation(query string) bool {
	return strings.HasPrefix(query, "DEFINE") ||
		strings.HasPrefix(query, "REMOVE") ||
		strings.Contains(query, "NAMESPACE") ||
		strings.Contains(query, "DATABASE")
}

// isCustomNil checks for CustomNil type.
func isCustomNil(result any) bool {
	_, ok := result.(models.CustomNil)
	return ok
}
