package sql

import (
	"fmt"
)

const (
	dialectMysql    = "mysql"
	dialectPostgres = "postgres"

	quoteBack   = "`"
	quoteDouble = `"`
)

// BindVarType represents different type of bindvars in SQL queries.
type BindVarType uint

const (
	UNKNOWN BindVarType = iota + 1
	QUESTION
	DOLLAR
)

// isPostgresFamily reports whether dialect runs on the postgres driver against a
// PostgreSQL-protocol server, and so takes PostgreSQL syntax: double-quoted
// identifiers and $N placeholders.
func isPostgresFamily(dialect string) bool {
	switch dialect {
	case dialectPostgres, supabaseDialect, cockroachDB:
		return true
	default:
		return false
	}
}

func bindType(dialect string) BindVarType {
	switch {
	case dialect == dialectMysql:
		return QUESTION
	case isPostgresFamily(dialect):
		return DOLLAR
	default:
		return UNKNOWN
	}
}

func bindVar(dialect string, position int) string {
	if DOLLAR == bindType(dialect) {
		return fmt.Sprintf("$%v", position)
	}

	return "?"
}
func quote(dialect string) string {
	if isPostgresFamily(dialect) {
		return quoteDouble
	}

	return quoteBack
}

func quotedString(q, s string) string {
	return fmt.Sprintf("%s%s%s", q, s, q)
}
