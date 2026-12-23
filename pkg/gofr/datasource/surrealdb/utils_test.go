package surrealdb

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/surrealdb/surrealdb.go/pkg/models"
)

func Test_clean(t *testing.T) {
	tests := []struct {
		desc  string
		input string
		want  string
	}{
		{desc: "empty string", input: "", want: ""},
		{desc: "collapses whitespace", input: "SELECT  *\n\tFROM   users", want: "SELECT * FROM users"},
		{desc: "trims surrounding whitespace", input: "  query  ", want: "query"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, clean(tc.input))
		})
	}
}

func TestQueryLog_PrettyPrint(t *testing.T) {
	tests := []struct {
		desc         string
		log          QueryLog
		expContains  []string
		expNamespace string
		expDatabase  string
	}{
		{
			desc:         "defaults applied for empty fields",
			log:          QueryLog{Query: "SELECT  *   FROM users", OperationName: "select", Duration: 12},
			expContains:  []string{"select", "SRLDB", "12", "default:default", "SELECT * FROM users"},
			expNamespace: defaultValue,
			expDatabase:  defaultValue,
		},
		{
			desc: "configured namespace and database are kept",
			log: QueryLog{Query: "INSERT INTO users", OperationName: "insert", Duration: 5,
				Namespace: "ns", Database: "db", ID: "1", Filter: "f", Update: "u"},
			expContains:  []string{"insert", "SRLDB", "db:ns", "INSERT INTO users"},
			expNamespace: "ns",
			expDatabase:  "db",
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			var buf bytes.Buffer

			tc.log.PrettyPrint(&buf)

			for _, s := range tc.expContains {
				assert.Contains(t, buf.String(), s)
			}

			assert.Equal(t, tc.expNamespace, tc.log.Namespace)
			assert.Equal(t, tc.expDatabase, tc.log.Database)
			assert.NotNil(t, tc.log.ID)
			assert.NotNil(t, tc.log.Filter)
			assert.NotNil(t, tc.log.Update)
		})
	}
}

func Test_isAdministrativeOperation(t *testing.T) {
	tests := []struct {
		desc  string
		query string
		want  bool
	}{
		{desc: "define statement", query: "DEFINE TABLE users;", want: true},
		{desc: "remove statement", query: "REMOVE TABLE users;", want: true},
		{desc: "namespace keyword", query: "INFO FOR NAMESPACE;", want: true},
		{desc: "database keyword", query: "INFO FOR DATABASE;", want: true},
		{desc: "data query", query: "SELECT * FROM users", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, isAdministrativeOperation(tc.query))
		})
	}
}

func Test_nameStatement(t *testing.T) {
	tests := []struct {
		desc    string
		input   string
		want    string
		wantErr bool
	}{
		{desc: "plain name", input: "ns", want: "`ns`"},
		{desc: "hyphen", input: "tenant-1", want: "`tenant-1`"},
		{desc: "reserved word", input: "select", want: "`select`"},
		{desc: "semicolon and spaces", input: "a; b", want: "`a; b`"},
		{desc: "surrounding spaces dropped", input: "  ns\t", want: "`ns`"},
		{desc: "inner spaces kept", input: " a b ", want: "`a b`"},
		{desc: "angle brackets unwrapped", input: "⟨tenant-1⟩", want: "`tenant-1`"},
		{desc: "angle brackets with surrounding spaces", input: " ⟨ns⟩ ", want: "`ns`"},
		{desc: "spaces inside angle brackets kept", input: "⟨ ns ⟩", want: "` ns `"},
		{desc: "opening angle bracket only", input: "⟨ns", want: "`⟨ns`"},
		{desc: "closing angle bracket only", input: "ns⟩", want: "`ns⟩`"},
		{desc: "backticks unwrapped", input: " `tenant-1` ", want: "`tenant-1`"},
		{desc: "IF NOT EXISTS stays outside the quotes", input: "IF NOT EXISTS tenant-1", want: "IF NOT EXISTS `tenant-1`"},
		{desc: "keywords in any case, with extra spaces", input: " if  not exists  ns", want: "if  not exists `ns`"},
		{desc: "OVERWRITE before a quoted name", input: "OVERWRITE ⟨ns⟩", want: "OVERWRITE `ns`"},
		{desc: "keyword only as a prefix of the name", input: "overwrite-1", want: "`overwrite-1`"},
		{desc: "quoted name that is a keyword", input: "`OVERWRITE`", want: "`OVERWRITE`"},
		{desc: "second statement after the keywords", input: "OVERWRITE a; REMOVE DATABASE b", want: "OVERWRITE `a; REMOVE DATABASE b`"},
		{desc: "keywords without a name", input: "IF NOT EXISTS ", wantErr: true},
		{desc: "empty backticks", input: "``", wantErr: true},
		{desc: "single backtick", input: "`", wantErr: true},
		{desc: "backtick inside backticks", input: "`a`b`", wantErr: true},
		{desc: "backslash inside backticks", input: "`a\\`", wantErr: true},
		{desc: "empty", input: "", wantErr: true},
		{desc: "spaces only", input: "   ", wantErr: true},
		{desc: "empty angle brackets", input: "⟨⟩", wantErr: true},
		{desc: "backslash inside angle brackets", input: `⟨a\⟩b⟩`, wantErr: true},
		{desc: "backtick", input: "a`b", wantErr: true},
		{desc: "backslash", input: `a\`, wantErr: true},
		{desc: "NUL byte", input: "a\x00b", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			got, err := nameStatement("DEFINE DATABASE", tc.input, defineKeywords)

			if tc.wantErr {
				require.ErrorIs(t, err, errInvalidIdentifier)
				assert.Empty(t, got)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, "DEFINE DATABASE "+tc.want+";", got)
		})
	}
}

func Test_isCustomNil(t *testing.T) {
	tests := []struct {
		desc   string
		result any
		want   bool
	}{
		{desc: "custom nil value", result: models.CustomNil{}, want: true},
		{desc: "none value", result: models.None, want: true},
		{desc: "nil", result: nil, want: false},
		{desc: "string", result: "value", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, isCustomNil(tc.result))
		})
	}
}
