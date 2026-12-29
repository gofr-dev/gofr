package sql

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

var (
	errDB     = testutil.CustomError{ErrorMessage: "DB error"}
	errSyntax = testutil.CustomError{ErrorMessage: "syntax error"}
	errBegin  = testutil.CustomError{ErrorMessage: "begin failed"}
)

func getDB(t *testing.T, logLevel logging.Level) (*DB, sqlmock.Sqlmock) {
	t.Helper()

	mockDB, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual), sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatalf("an error '%s' was not expected when opening a stub database connection", err)
	}

	db := &DB{
		DB:         mockDB,
		logger:     logging.NewMockLogger(logLevel),
		config:     &DBConfig{},
		stopSignal: make(chan struct{}),
		closeOnce:  sync.Once{},
	}

	return db, mock
}

func getTransaction(db *DB, mock sqlmock.Sqlmock) *Tx {
	mock.ExpectBegin()

	tx, _ := db.Begin()

	return tx
}

// setupMetrics attaches a mock Metrics to db with one RecordHistogram expectation.
// opType accepts a specific string (e.g. "SELECT") or gomock.Any().
func setupMetrics(t *testing.T, db *DB, opType any) {
	t.Helper()

	m := NewMockMetrics(gomock.NewController(t))
	db.metrics = m
	m.EXPECT().RecordHistogram(gomock.Any(), "app_sql_stats",
		gomock.Any(), "hostname", gomock.Any(), "database", gomock.Any(), "type", opType)
}

// --- DB.Select tests ---

func TestDB_SelectSingleColumnFromIntToString(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	mock.ExpectQuery("select id from users").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2))
	setupMetrics(t, db, gomock.Any())

	ids := make([]string, 0)
	db.Select(t.Context(), &ids, "select id from users")

	assert.Equal(t, []string{"1", "2"}, ids, "TEST Failed.\n")
}

func TestDB_SelectSingleColumnFromStringToString(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	mock.ExpectQuery("select id from users").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("1").AddRow("2"))
	setupMetrics(t, db, gomock.Any())

	ids := make([]string, 0)
	db.Select(t.Context(), &ids, "select id from users")

	assert.Equal(t, []string{"1", "2"}, ids, "TEST Failed.\n")
}

func TestDB_SelectSingleColumnFromIntToInt(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	mock.ExpectQuery("select id from users").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2))
	setupMetrics(t, db, gomock.Any())

	ids := make([]int, 0)
	db.Select(t.Context(), &ids, "select id from users")

	assert.Equal(t, []int{1, 2}, ids, "TEST Failed.\n")
}

func TestDB_SelectSingleColumnCustomTypes(t *testing.T) {
	type (
		CustomInt int
		CustomStr string
	)

	t.Run("int to CustomInt", func(t *testing.T) {
		db, mock := getDB(t, logging.INFO)
		defer db.DB.Close()

		mock.ExpectQuery("select id from users").
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2))
		setupMetrics(t, db, gomock.Any())

		ids := make([]CustomInt, 0)
		db.Select(t.Context(), &ids, "select id from users")

		assert.Equal(t, []CustomInt{1, 2}, ids, "TEST Failed.\n")
	})

	t.Run("string to CustomInt", func(t *testing.T) {
		db, mock := getDB(t, logging.INFO)
		defer db.DB.Close()

		mock.ExpectQuery("select id from users").
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("1").AddRow("2"))
		setupMetrics(t, db, gomock.Any())

		ids := make([]CustomInt, 0)
		db.Select(t.Context(), &ids, "select id from users")

		assert.Equal(t, []CustomInt{1, 2}, ids, "TEST Failed.\n")
	})

	t.Run("string to CustomStr", func(t *testing.T) {
		db, mock := getDB(t, logging.INFO)
		defer db.DB.Close()

		mock.ExpectQuery("select id from users").
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("1").AddRow("2"))
		setupMetrics(t, db, gomock.Any())

		ids := make([]CustomStr, 0)
		db.Select(t.Context(), &ids, "select id from users")

		assert.Equal(t, []CustomStr{"1", "2"}, ids, "TEST Failed.\n")
	})
}

func TestDB_SelectContextError(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(time.Microsecond))

	time.Sleep(1 * time.Millisecond)

	defer cancel()

	db, _ := getDB(t, logging.DEBUG)
	defer db.DB.Close()

	// the query won't run, since context is past deadline and the function will simply return
	db.Select(ctx, nil, "select 1")
}

func TestDB_SelectDataPointerError(t *testing.T) {
	out := testutil.StderrOutputForFunc(func() {
		db, _ := getDB(t, logging.INFO)
		defer db.DB.Close()

		db.Select(t.Context(), nil, "select 1")
	})

	assert.Contains(t, out, "we did not get a pointer. data is not settable.", "TEST Failed.\n")
}

func TestDB_SelectDataPointerNotExpected(t *testing.T) {
	m := make(map[int]int)

	out := testutil.StdoutOutputForFunc(func() {
		db, _ := getDB(t, logging.DEBUG)
		defer db.DB.Close()

		db.Select(t.Context(), &m, "select id from users")
	})

	assert.Contains(t, out, "a pointer to map was not expected.", "TEST Failed.\n")
}

func TestDB_SelectSingleColumnError(t *testing.T) {
	ids := make([]string, 0)

	out := testutil.StderrOutputForFunc(func() {
		db, mock := getDB(t, logging.INFO)
		defer db.DB.Close()

		mock.ExpectQuery("select id from users").WillReturnError(errDB)
		setupMetrics(t, db, gomock.Any())

		db.Select(t.Context(), &ids, "select id from users")
	})

	assert.Contains(t, out, "DB error", "TEST Failed.\n")
	assert.Equal(t, []string{}, ids, "TEST Failed.\n")
}

func TestDB_SelectSingleRowMultiColumn(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	mock.ExpectQuery("select 1 user").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "image"}).
			AddRow("1", "Vikash", "http://via.placeholder.com/150"))
	setupMetrics(t, db, gomock.Any())

	type user struct {
		Name  string
		ID    int
		Image string
	}

	u := user{}
	db.Select(t.Context(), &u, "select 1 user")

	assert.Equal(t, user{Name: "Vikash", ID: 1, Image: "http://via.placeholder.com/150"}, u, "TEST Failed.\n")
}

func TestDB_SelectSingleRowMultiColumnWithTags(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	mock.ExpectQuery("select 1 user").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "image_url"}).
			AddRow("1", "Vikash", "http://via.placeholder.com/150"))
	setupMetrics(t, db, gomock.Any())

	type user struct {
		Name  string
		ID    int
		Image string `db:"image_url"`
	}

	u := user{}
	db.Select(t.Context(), &u, "select 1 user")

	assert.Equal(t, user{Name: "Vikash", ID: 1, Image: "http://via.placeholder.com/150"}, u, "TEST Failed.\n")
}

func TestDB_SelectMultiRowMultiColumnWithTags(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	mock.ExpectQuery("select users").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "image_url"}).
			AddRow("1", "Vikash", "http://via.placeholder.com/150").
			AddRow("2", "Gofr", ""))
	setupMetrics(t, db, gomock.Any())

	type user struct {
		Name  string
		ID    int
		Image string `db:"image_url"`
	}

	users := []user{}
	db.Select(t.Context(), &users, "select users")

	assert.Equal(t, []user{
		{Name: "Vikash", ID: 1, Image: "http://via.placeholder.com/150"},
		{Name: "Gofr", ID: 2},
	}, users, "TEST Failed.\n")
}

func TestDB_SelectStructSliceScanError(t *testing.T) {
	type user struct {
		Name  string
		ID    int
		Image string `db:"image_url"`
	}

	users := []user{}

	var errOut string

	debugOut := testutil.StdoutOutputForFunc(func() {
		errOut = testutil.StderrOutputForFunc(func() {
			db, mock := getDB(t, logging.DEBUG)
			defer db.DB.Close()

			mock.ExpectQuery("select users").
				WillReturnRows(sqlmock.NewRows([]string{"id", "name", "image_url"}).
					AddRow("1", "Vikash", "http://via.placeholder.com/150").
					AddRow("2", nil, "http://via.placeholder.com/200").
					AddRow("secret_val", "BadID", "http://via.placeholder.com/250").
					AddRow("3", "Gofr", "http://via.placeholder.com/300"))
			setupMetrics(t, db, gomock.Any())

			db.Select(t.Context(), &users, "select users")
		})
	})

	assert.Contains(t, errOut, "Select skipped 2 rows that failed to scan")
	assert.Equal(t, 1, strings.Count(errOut, "Select skipped"))
	assert.NotContains(t, errOut, "secret_val")
	assert.NotContains(t, errOut, "error scanning row:")
	assert.Equal(t, 2, strings.Count(debugOut, "error scanning row:"))
	assert.Equal(t, []user{
		{Name: "Vikash", ID: 1, Image: "http://via.placeholder.com/150"},
		{Name: "Gofr", ID: 3, Image: "http://via.placeholder.com/300"},
	}, users)
}

func TestDB_SelectSingleColumnScanError(t *testing.T) {
	ids := make([]int, 0)

	var errOut string

	debugOut := testutil.StdoutOutputForFunc(func() {
		errOut = testutil.StderrOutputForFunc(func() {
			db, mock := getDB(t, logging.DEBUG)
			defer db.DB.Close()

			mock.ExpectQuery("select id from users").
				WillReturnRows(sqlmock.NewRows([]string{"id"}).
					AddRow(1).
					AddRow(nil).
					AddRow("secret_val").
					AddRow(3))
			setupMetrics(t, db, gomock.Any())

			db.Select(t.Context(), &ids, "select id from users")
		})
	})

	assert.Contains(t, errOut, "Select skipped 2 rows that failed to scan")
	assert.Equal(t, 1, strings.Count(errOut, "Select skipped"))
	assert.NotContains(t, errOut, "secret_val")
	assert.NotContains(t, errOut, "error scanning row:")
	assert.Equal(t, 2, strings.Count(debugOut, "error scanning row:"))
	assert.Equal(t, []int{1, 3}, ids)
}

func TestDB_SelectSingleRowScanError(t *testing.T) {
	type user struct {
		Name  string
		ID    int
		Image string `db:"image_url"`
	}

	u := user{}

	var errOut string

	debugOut := testutil.StdoutOutputForFunc(func() {
		errOut = testutil.StderrOutputForFunc(func() {
			db, mock := getDB(t, logging.DEBUG)
			defer db.DB.Close()

			mock.ExpectQuery("select 1 user").
				WillReturnRows(sqlmock.NewRows([]string{"id", "name", "image_url"}).
					AddRow(2, nil, "img"))
			setupMetrics(t, db, gomock.Any())

			db.Select(t.Context(), &u, "select 1 user")
		})
	})

	assert.Contains(t, errOut, "Select skipped 1 rows that failed to scan")
	assert.NotContains(t, errOut, "error scanning row:")
	assert.Contains(t, debugOut, "error scanning row:")
	assert.Equal(t, user{}, u)
}

func TestDB_SelectSliceRowsClosed(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	mockRows := sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2)
	mock.ExpectQuery("select id from users").WillReturnRows(mockRows)

	setupMetrics(t, db, gomock.Any())

	ids := make([]int, 0)
	db.Select(t.Context(), &ids, "select id from users")

	assert.NoError(t, mock.ExpectationsWereMet(), "rows were not closed after Select on slice")
}

func TestDB_SelectStructRowsClosed(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	type user struct {
		ID   int
		Name string
	}

	mockRows := sqlmock.NewRows([]string{"id", "name"}).AddRow(1, "Alice")
	mock.ExpectQuery("select from users").WillReturnRows(mockRows)
	setupMetrics(t, db, gomock.Any())

	u := user{}
	db.Select(t.Context(), &u, "select from users")

	assert.NoError(t, mock.ExpectationsWereMet(), "rows were not closed after Select on struct")
}

func TestDB_SelectSliceRowsIterationError(t *testing.T) {
	rowIterErr := testutil.CustomError{ErrorMessage: "row iteration error"}

	out := testutil.StderrOutputForFunc(func() {
		db, mock := getDB(t, logging.INFO)
		defer db.DB.Close()

		mock.ExpectQuery("select id from users").
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2).RowError(1, rowIterErr))
		setupMetrics(t, db, gomock.Any())

		ids := make([]int, 0)
		db.Select(t.Context(), &ids, "select id from users")
	})

	assert.Contains(t, out, "row iteration error", "rows.Err() value should be logged, not the query error")
}

func TestDB_SelectStructRowsIterationError(t *testing.T) {
	rowIterErr := testutil.CustomError{ErrorMessage: "row iteration error"}

	out := testutil.StderrOutputForFunc(func() {
		db, mock := getDB(t, logging.INFO)
		defer db.DB.Close()

		type user struct {
			ID   int
			Name string
		}

		mock.ExpectQuery("select from users").
			WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(1, "Alice").AddRow(2, "Bob").RowError(1, rowIterErr))
		setupMetrics(t, db, gomock.Any())

		u := user{}
		db.Select(t.Context(), &u, "select from users")
	})

	assert.Contains(t, out, "row iteration error", "rows.Err() value should be logged, not the query error")
}

// --- DB method tests ---

func TestDB_Query(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name:  "success",
			query: "SELECT 1",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT 1").WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow("1"))
			},
			logContains: "Query SELECT 1",
		},
		{
			name:  "error",
			query: "SELECT",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT ").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "Query SELECT",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "SELECT")

				tc.setupMock(mock)

				rows, err := db.Query(tc.query)
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, rows)
				} else {
					require.NoError(t, err)
					require.NoError(t, rows.Err())
					assert.NotNil(t, rows)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestDB_QueryContext(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name:  "success",
			query: "SELECT 1",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT 1").WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow("1"))
			},
			logContains: "QueryContext SELECT 1",
		},
		{
			name:  "error",
			query: "SELECT",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT ").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "QueryContext SELECT",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "SELECT")

				tc.setupMock(mock)

				rows, err := db.QueryContext(t.Context(), tc.query)
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, rows)
				} else {
					require.NoError(t, err)
					require.NoError(t, rows.Err())
					assert.NotNil(t, rows)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestDB_QueryRow(t *testing.T) {
	out := testutil.StdoutOutputForFunc(func() {
		db, mock := getDB(t, logging.DEBUG)
		defer db.DB.Close()

		setupMetrics(t, db, "SELECT")

		mock.ExpectQuery("SELECT name FROM employee WHERE id = ?").WithArgs(1).
			WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("jhon"))

		row := db.QueryRow("SELECT name FROM employee WHERE id = ?", 1)
		assert.NotNil(t, row)
	})

	assert.Contains(t, out, "QueryRow SELECT name FROM employee WHERE id = ?")
}

func TestDB_QueryRowContext(t *testing.T) {
	out := testutil.StdoutOutputForFunc(func() {
		db, mock := getDB(t, logging.DEBUG)
		defer db.DB.Close()

		setupMetrics(t, db, "SELECT")

		mock.ExpectQuery("SELECT name FROM employee WHERE id = ?").WithArgs(1)

		row := db.QueryRowContext(t.Context(), "SELECT name FROM employee WHERE id = ?", 1)
		assert.NotNil(t, row)
	})

	assert.Contains(t, out, "QueryRowContext SELECT name FROM employee WHERE id = ?")
}

func TestDB_Exec(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name:  "success",
			query: "INSERT INTO employee VALUES(?, ?)",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectExec("INSERT INTO employee VALUES(?, ?)").
					WithArgs(2, "doe").WillReturnResult(sqlmock.NewResult(1, 1))
			},
			logContains: "Exec INSERT INTO employee VALUES(?, ?)",
		},
		{
			name:  "error",
			query: "INSERT INTO employee VALUES(?, ?",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectExec("INSERT INTO employee VALUES(?, ?").
					WithArgs(2, "doe").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "Exec INSERT INTO employee VALUES(?, ?",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "INSERT")

				tc.setupMock(mock)

				res, err := db.Exec(tc.query, 2, "doe")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, res)
				} else {
					require.NoError(t, err)
					assert.NotNil(t, res)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestDB_ExecContext(t *testing.T) {
	tests := []struct {
		name        string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name: "success",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectExec("INSERT INTO employee VALUES(?, ?)").
					WithArgs(2, "doe").WillReturnResult(sqlmock.NewResult(1, 1))
			},
			logContains: "ExecContext INSERT INTO employee VALUES(?, ?)",
		},
		{
			name: "error",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectExec("INSERT INTO employee VALUES(?, ?)").
					WithArgs(2, "doe").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "ExecContext INSERT INTO employee VALUES(?, ?)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "INSERT")

				tc.setupMock(mock)

				res, err := db.ExecContext(t.Context(), "INSERT INTO employee VALUES(?, ?)", 2, "doe")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, res)
				} else {
					require.NoError(t, err)
					assert.NotNil(t, res)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestDB_Prepare(t *testing.T) {
	tests := []struct {
		name        string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name: "success",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPrepare("SELECT name FROM employee WHERE id = ?")
			},
			logContains: "Prepare SELECT name FROM employee WHERE id = ?",
		},
		{
			name: "error",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPrepare("SELECT name FROM employee WHERE id = ?").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "Prepare SELECT name FROM employee WHERE id = ?",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "SELECT")

				tc.setupMock(mock)

				stmt, err := db.Prepare("SELECT name FROM employee WHERE id = ?")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, stmt)
				} else {
					require.NoError(t, err)
					assert.NotNil(t, stmt)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestDB_PrepareContext(t *testing.T) {
	tests := []struct {
		name      string
		setupMock func(sqlmock.Sqlmock)
		wantErr   bool
	}{
		{
			name: "success",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPrepare("SELECT name FROM employee WHERE id = ?")
			},
		},
		{
			name: "error",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPrepare("SELECT name FROM employee WHERE id = ?").WillReturnError(errSyntax)
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "SELECT")

				tc.setupMock(mock)

				stmt, err := db.PrepareContext(t.Context(), "SELECT name FROM employee WHERE id = ?")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, stmt)
				} else {
					require.NoError(t, err)
					assert.NotNil(t, stmt)
				}
			})

			assert.Contains(t, out, "PrepareContext SELECT name FROM employee WHERE id = ?")
		})
	}
}

func TestDB_Begin(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(sqlmock.Sqlmock)
		wantErr error
	}{
		{
			name:  "success",
			setup: func(mock sqlmock.Sqlmock) { mock.ExpectBegin() },
		},
		{
			name:    "error",
			setup:   func(mock sqlmock.Sqlmock) { mock.ExpectBegin().WillReturnError(errBegin) },
			wantErr: errBegin,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := getDB(t, logging.INFO)
			defer db.DB.Close()

			tc.setup(mock)

			tx, err := db.Begin()
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.Equal(t, tc.wantErr, err)
				assert.Nil(t, tx)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, tx)
			}
		})
	}
}

// DB embeds *sql.DB, so the promoted BeginTx is part of DB's public API. Shadowing it with
// a different signature would break applications that store its result as a *sql.Tx.
var _ func(*DB, context.Context, *sql.TxOptions) (*sql.Tx, error) = (*DB).BeginTx

func TestDB_BeginTxContext(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	tests := []struct {
		name    string
		ctx     context.Context
		setup   func(sqlmock.Sqlmock)
		wantErr error
	}{
		{
			name: "success returns a logging transaction",
			ctx:  t.Context(),
			setup: func(mock sqlmock.Sqlmock) {
				mock.ExpectBegin()
				mock.ExpectExec("UPDATE employee SET name = ?").WithArgs("doe").
					WillReturnResult(sqlmock.NewResult(0, 1))
			},
		},
		{
			name:    "begin error",
			ctx:     t.Context(),
			setup:   func(mock sqlmock.Sqlmock) { mock.ExpectBegin().WillReturnError(errBegin) },
			wantErr: errBegin,
		},
		{
			name:    "context already canceled",
			ctx:     canceled,
			setup:   func(sqlmock.Sqlmock) {},
			wantErr: context.Canceled,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				tc.setup(mock)

				tx, err := db.BeginTxContext(tc.ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
					assert.Nil(t, tx)
				} else {
					require.NoError(t, err)

					_, err = tx.ExecContext(tc.ctx, "UPDATE employee SET name = ?", "doe")
					require.NoError(t, err)
				}

				require.NoError(t, mock.ExpectationsWereMet())
			})

			if tc.wantErr == nil {
				assert.Contains(t, out, "TxExecContext UPDATE employee SET name = ?")
			}
		})
	}

	// sqlmock discards TxOptions, so a recording connector checks they reach the driver.
	t.Run("options reach the driver", func(t *testing.T) {
		var got driver.TxOptions

		db := &DB{DB: sql.OpenDB(optsConnector{got: &got}), config: &DBConfig{}}
		defer db.DB.Close()

		tx, err := db.BeginTxContext(t.Context(), &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true})
		require.NoError(t, err)
		require.NoError(t, tx.Commit())

		assert.Equal(t, driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelSerializable), ReadOnly: true}, got)
	})
}

// optsConnector opens connections that record the options BeginTxContext passes to the driver.
type optsConnector struct{ got *driver.TxOptions }

func (c optsConnector) Connect(context.Context) (driver.Conn, error) { return optsConn(c), nil }

func (optsConnector) Driver() driver.Driver { return nil }

type optsConn struct{ got *driver.TxOptions }

func (optsConn) Prepare(string) (driver.Stmt, error) { return nil, errDB }

func (optsConn) Close() error { return nil }

func (optsConn) Begin() (driver.Tx, error) { return nil, errBegin }

func (c optsConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	*c.got = opts

	return optsTx{}, nil
}

type optsTx struct{}

func (optsTx) Commit() error { return nil }

func (optsTx) Rollback() error { return nil }

func TestDB_Close(t *testing.T) {
	db, mock := getDB(t, logging.INFO)

	mock.ExpectClose()

	err := db.Close()

	require.NoError(t, err)
}

func TestDB_CloseWhenNil(t *testing.T) {
	db := &DB{stopSignal: make(chan struct{})}
	assert.NoError(t, db.Close())
}

func TestDB_Dialect(t *testing.T) {
	db, _ := getDB(t, logging.INFO)
	defer db.Close()

	db.config.Dialect = "postgresql"
	require.Equal(t, "postgresql", db.Dialect())
}

func TestDB_Ping(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(sqlmock.Sqlmock)
		wantErr error
	}{
		{
			name: "success",
			setup: func(mock sqlmock.Sqlmock) {
				mock.ExpectPing()
				mock.ExpectPing().WillReturnError(nil)
			},
		},
		{
			name:    "failure",
			setup:   func(mock sqlmock.Sqlmock) { mock.ExpectPing().WillReturnError(sql.ErrConnDone) },
			wantErr: sql.ErrConnDone,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := getDB(t, logging.DEBUG)
			defer db.DB.Close()

			db.metrics = NewMockMetrics(gomock.NewController(t))

			tc.setup(mock)

			err := db.PingContext(t.Context())
			if tc.wantErr != nil {
				assert.Equal(t, tc.wantErr, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestDB_sendOperationStats_RecordsMilliseconds(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)

	db := &DB{
		logger:     logging.NewMockLogger(logging.DEBUG),
		config:     &DBConfig{HostName: "host", Database: "db"},
		metrics:    mockMetrics,
		stopSignal: make(chan struct{}),
	}

	start := time.Now().Add(-1500 * time.Millisecond) // 1.5 seconds ago

	mockMetrics.EXPECT().RecordHistogram(
		gomock.Any(), "app_sql_stats",
		gomock.Cond(func(v float64) bool { return v >= 1500 && v < 1510 }),
		"hostname", "host", "database", "db", "type", "SELECT",
	)

	db.sendOperationStats(start, "SELECT", "SELECT * FROM users")
}

// queryLogRecorder is a datasource.Logger that keeps every *Log passed to Debug,
// so a test can assert on the logged Args rather than on printed output.
type queryLogRecorder struct {
	logs []*Log
}

func (r *queryLogRecorder) Debug(args ...any) {
	for _, a := range args {
		if l, ok := a.(*Log); ok {
			r.logs = append(r.logs, l)
		}
	}
}

func (*queryLogRecorder) Debugf(string, ...any) {}
func (*queryLogRecorder) Info(...any)           {}
func (*queryLogRecorder) Infof(string, ...any)  {}
func (*queryLogRecorder) Warn(...any)           {}
func (*queryLogRecorder) Warnf(string, ...any)  {}
func (*queryLogRecorder) Error(...any)          {}
func (*queryLogRecorder) Errorf(string, ...any) {}

func TestSendStats(t *testing.T) {
	const query = "UPDATE employee SET name = ? WHERE id = ?"

	testCases := []struct {
		desc     string
		hideArgs bool
		run      func(t *testing.T, db *DB, mock sqlmock.Sqlmock)
		wantArgs []any
	}{
		{
			desc: "args shown by default",
			run: func(_ *testing.T, db *DB, _ sqlmock.Sqlmock) {
				sendStats(db.logger, nil, db.config, time.Now(), "Exec", query, "doe", 2)
			},
			wantArgs: []any{"doe", 2},
		},
		{
			desc:     "args masked when hidden",
			hideArgs: true,
			run: func(_ *testing.T, db *DB, _ sqlmock.Sqlmock) {
				sendStats(db.logger, nil, db.config, time.Now(), "Exec", query, "doe", 2)
			},
			wantArgs: []any{redactedPassword, redactedPassword},
		},
		{
			desc:     "no args stays empty when hidden",
			hideArgs: true,
			run: func(_ *testing.T, db *DB, _ sqlmock.Sqlmock) {
				sendStats(db.logger, nil, db.config, time.Now(), "Exec", "SELECT 1")
			},
			wantArgs: nil,
		},
		{
			desc:     "args masked inside a transaction",
			hideArgs: true,
			run: func(t *testing.T, db *DB, mock sqlmock.Sqlmock) {
				t.Helper()

				tx := getTransaction(db, mock)
				mock.ExpectExec(query).WithArgs("doe", 2).WillReturnResult(sqlmock.NewResult(1, 1))

				_, err := tx.Exec(query, "doe", 2)
				require.NoError(t, err)
			},
			wantArgs: []any{redactedPassword, redactedPassword},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			db, mock := getDB(t, logging.DEBUG)
			defer db.DB.Close()

			recorder := &queryLogRecorder{}
			db.logger = recorder
			db.config.hideArgs = tc.hideArgs

			tc.run(t, db, mock)

			require.NotEmpty(t, recorder.logs)

			last := recorder.logs[len(recorder.logs)-1]
			assert.Equal(t, tc.wantArgs, last.Args)
		})
	}
}

// --- Tx method tests ---

func TestTx_Query(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name:  "success",
			query: "SELECT 1",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT 1").WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow("1"))
			},
			logContains: "Query SELECT 1",
		},
		{
			name:  "error",
			query: "SELECT",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT ").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "Query SELECT",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "SELECT")

				tx := getTransaction(db, mock)
				tc.setupMock(mock)

				rows, err := tx.Query(tc.query)
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, rows)
				} else {
					require.NoError(t, err)
					require.NoError(t, rows.Err())
					assert.NotNil(t, rows)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestTx_QueryContext(t *testing.T) {
	tests := []struct {
		name      string
		setupMock func(sqlmock.Sqlmock)
		wantErr   bool
	}{
		{
			name: "success",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT 1").WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow("1"))
			},
		},
		{
			name: "error",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("SELECT 1").WillReturnError(errSyntax)
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "SELECT")

				tx := getTransaction(db, mock)
				tc.setupMock(mock)

				rows, err := tx.QueryContext(t.Context(), "SELECT 1")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, rows)
				} else {
					require.NoError(t, err)
					require.NoError(t, rows.Err())
					assert.NotNil(t, rows)
				}
			})

			assert.Contains(t, out, "TxQueryContext SELECT 1")
		})
	}
}

func TestTx_QueryRow(t *testing.T) {
	out := testutil.StdoutOutputForFunc(func() {
		db, mock := getDB(t, logging.DEBUG)
		defer db.DB.Close()

		setupMetrics(t, db, "SELECT")

		tx := getTransaction(db, mock)

		mock.ExpectQuery("SELECT name FROM employee WHERE id = ?").WithArgs(1).
			WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("jhon"))

		row := tx.QueryRow("SELECT name FROM employee WHERE id = ?", 1)
		assert.NotNil(t, row)
	})

	assert.Contains(t, out, "QueryRow SELECT name FROM employee WHERE id = ?")
}

func TestTx_QueryRowContext(t *testing.T) {
	out := testutil.StdoutOutputForFunc(func() {
		db, mock := getDB(t, logging.DEBUG)
		defer db.DB.Close()

		setupMetrics(t, db, "SELECT")

		tx := getTransaction(db, mock)

		mock.ExpectQuery("SELECT name FROM employee WHERE id = ?").WithArgs(1)

		row := tx.QueryRowContext(t.Context(), "SELECT name FROM employee WHERE id = ?", 1)
		assert.NotNil(t, row)
	})

	assert.Contains(t, out, "QueryRowContext SELECT name FROM employee WHERE id = ?")
}

func TestTx_Exec(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name:  "success",
			query: "INSERT INTO employee VALUES(?, ?)",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectExec("INSERT INTO employee VALUES(?, ?)").
					WithArgs(2, "doe").WillReturnResult(sqlmock.NewResult(1, 1))
			},
			logContains: "TxExec INSERT INTO employee VALUES(?, ?)",
		},
		{
			name:  "error",
			query: "INSERT INTO employee VALUES(?, ?",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectExec("INSERT INTO employee VALUES(?, ?").
					WithArgs(2, "doe").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "TxExec INSERT INTO employee VALUES(?, ?",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "INSERT")

				tx := getTransaction(db, mock)
				tc.setupMock(mock)

				res, err := tx.Exec(tc.query, 2, "doe")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, res)
				} else {
					require.NoError(t, err)
					assert.NotNil(t, res)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestTx_ExecContext(t *testing.T) {
	tests := []struct {
		name        string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name: "success",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectExec("INSERT INTO employee VALUES(?, ?)").
					WithArgs(2, "doe").WillReturnResult(sqlmock.NewResult(1, 1))
			},
			logContains: "ExecContext INSERT INTO employee VALUES(?, ?)",
		},
		{
			name: "error",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectExec("INSERT INTO employee VALUES(?, ?)").
					WithArgs(2, "doe").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "ExecContext INSERT INTO employee VALUES(?, ?)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "INSERT")

				tx := getTransaction(db, mock)
				tc.setupMock(mock)

				res, err := tx.ExecContext(t.Context(), "INSERT INTO employee VALUES(?, ?)", 2, "doe")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, res)
				} else {
					require.NoError(t, err)
					assert.NotNil(t, res)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestTx_Prepare(t *testing.T) {
	tests := []struct {
		name        string
		setupMock   func(sqlmock.Sqlmock)
		wantErr     bool
		logContains string
	}{
		{
			name: "success",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPrepare("SELECT name FROM employee WHERE id = ?")
			},
			logContains: "Prepare SELECT name FROM employee WHERE id = ?",
		},
		{
			name: "error",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPrepare("SELECT name FROM employee WHERE id = ?").WillReturnError(errSyntax)
			},
			wantErr:     true,
			logContains: "Prepare SELECT name FROM employee WHERE id = ?",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "SELECT")

				tx := getTransaction(db, mock)
				tc.setupMock(mock)

				stmt, err := tx.Prepare("SELECT name FROM employee WHERE id = ?")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, stmt)
				} else {
					require.NoError(t, err)
					assert.NotNil(t, stmt)
				}
			})

			assert.Contains(t, out, tc.logContains)
		})
	}
}

func TestTx_PrepareContext(t *testing.T) {
	tests := []struct {
		name      string
		setupMock func(sqlmock.Sqlmock)
		wantErr   bool
	}{
		{
			name: "success",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPrepare("SELECT name FROM employee WHERE id = ?")
			},
		},
		{
			name: "error",
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectPrepare("SELECT name FROM employee WHERE id = ?").WillReturnError(errSyntax)
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "SELECT")

				tx := getTransaction(db, mock)
				tc.setupMock(mock)

				stmt, err := tx.PrepareContext(t.Context(), "SELECT name FROM employee WHERE id = ?")
				if tc.wantErr {
					require.Error(t, err)
					assert.Nil(t, stmt)
				} else {
					require.NoError(t, err)
					assert.NotNil(t, stmt)
				}
			})

			assert.Contains(t, out, "TxPrepareContext SELECT name FROM employee WHERE id = ?")
		})
	}
}

func TestTx_Commit(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(sqlmock.Sqlmock)
		wantErr error
	}{
		{
			name:  "success",
			setup: func(mock sqlmock.Sqlmock) { mock.ExpectCommit() },
		},
		{
			name:    "error",
			setup:   func(mock sqlmock.Sqlmock) { mock.ExpectCommit().WillReturnError(errDB) },
			wantErr: errDB,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "COMMIT")

				tx := getTransaction(db, mock)
				tc.setup(mock)

				err := tx.Commit()
				if tc.wantErr != nil {
					require.Error(t, err)
					assert.Equal(t, tc.wantErr, err)
				} else {
					require.NoError(t, err)
				}
			})

			assert.Contains(t, out, "TxCommit COMMIT")
		})
	}
}

func TestTx_Rollback(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(sqlmock.Sqlmock)
		wantErr error
	}{
		{
			name:  "success",
			setup: func(mock sqlmock.Sqlmock) { mock.ExpectRollback() },
		},
		{
			name:    "error",
			setup:   func(mock sqlmock.Sqlmock) { mock.ExpectRollback().WillReturnError(errDB) },
			wantErr: errDB,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				setupMetrics(t, db, "ROLLBACK")

				tx := getTransaction(db, mock)
				tc.setup(mock)

				err := tx.Rollback()
				if tc.wantErr != nil {
					require.Error(t, err)
					assert.Equal(t, tc.wantErr, err)
				} else {
					require.NoError(t, err)
				}
			})

			assert.Contains(t, out, "TxRollback ROLLBACK")
		})
	}
}

func TestTx_Rollback_AfterCommitIsNotRecorded(t *testing.T) {
	out := testutil.StdoutOutputForFunc(func() {
		db, mock := getDB(t, logging.DEBUG)
		defer db.DB.Close()

		// Only COMMIT is expected: a ROLLBACK stat would be an unexpected call and fail the test.
		setupMetrics(t, db, "COMMIT")

		tx := getTransaction(db, mock)
		mock.ExpectCommit()

		require.NoError(t, tx.Commit())

		err := tx.Rollback()
		require.ErrorIs(t, err, sql.ErrTxDone)
	})

	assert.Contains(t, out, "TxCommit COMMIT")
	assert.NotContains(t, out, "TxRollback")
}

func TestTx_Commit_AfterContextCanceledIsNotRecorded(t *testing.T) {
	out := testutil.StdoutOutputForFunc(func() {
		db, mock := getDB(t, logging.DEBUG)
		defer db.DB.Close()

		// No stat is expected: a COMMIT stat would be an unexpected call and fail the test.
		db.metrics = NewMockMetrics(gomock.NewController(t))

		ctx, cancel := context.WithCancel(t.Context())

		mock.ExpectBegin()
		mock.ExpectRollback()

		tx, err := db.BeginTxContext(ctx, nil)
		require.NoError(t, err)

		// database/sql rolls the transaction back itself once its context ends.
		cancel()
		require.Eventually(t, func() bool { return mock.ExpectationsWereMet() == nil },
			time.Second, time.Millisecond)

		err = tx.Commit()
		require.ErrorIs(t, err, sql.ErrTxDone)
	})

	assert.NotContains(t, out, "TxCommit")
}

func TestTx_Commit_RightAfterContextEndsIsNotRecorded(t *testing.T) {
	tests := []struct {
		name    string
		wantErr error
		// newCtx returns a context and a function that blocks until it has ended.
		newCtx func(parent context.Context) (context.Context, func())
	}{
		{
			name:    "canceled",
			wantErr: context.Canceled,
			newCtx: func(parent context.Context) (context.Context, func()) {
				ctx, cancel := context.WithCancel(parent)

				return ctx, cancel
			},
		},
		{
			name:    "deadline exceeded",
			wantErr: context.DeadlineExceeded,
			newCtx: func(parent context.Context) (context.Context, func()) {
				ctx, cancel := context.WithTimeout(parent, 10*time.Millisecond)

				return ctx, func() {
					<-ctx.Done()
					cancel()
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := testutil.StdoutOutputForFunc(func() {
				db, mock := getDB(t, logging.DEBUG)
				defer db.DB.Close()

				// No stat is expected: a COMMIT stat would be an unexpected call and fail the test.
				db.metrics = NewMockMetrics(gomock.NewController(t))

				mock.ExpectBegin()
				mock.ExpectRollback()

				ctx, endCtx := tc.newCtx(t.Context())

				tx, err := db.BeginTxContext(ctx, nil)
				require.NoError(t, err)

				endCtx()

				// Commit straight away, without waiting for database/sql's own rollback:
				// depending on timing it returns the context's error or sql.ErrTxDone,
				// and neither reaches the database.
				err = tx.Commit()
				require.Error(t, err)
				assert.True(t, errors.Is(err, tc.wantErr) || errors.Is(err, sql.ErrTxDone),
					"unexpected error: %v", err)

				require.Eventually(t, func() bool { return mock.ExpectationsWereMet() == nil },
					time.Second, time.Millisecond)
			})

			assert.NotContains(t, out, "TxCommit")
		})
	}
}

func TestContextIsPassedOn(t *testing.T) {
	tests := []struct {
		name string
		run  func(db *DB, mock sqlmock.Sqlmock, ctx context.Context) error
	}{
		{
			name: "Tx.QueryContext",
			run: func(db *DB, mock sqlmock.Sqlmock, ctx context.Context) error {
				tx := getTransaction(db, mock)
				mock.ExpectQuery("SELECT 1")

				rows, err := tx.QueryContext(ctx, "SELECT 1")
				if rows != nil {
					defer rows.Close()

					if rowsErr := rows.Err(); err == nil {
						err = rowsErr
					}
				}

				return err
			},
		},
		{
			name: "Tx.PrepareContext",
			run: func(db *DB, mock sqlmock.Sqlmock, ctx context.Context) error {
				tx := getTransaction(db, mock)
				mock.ExpectPrepare("SELECT 1")

				stmt, err := tx.PrepareContext(ctx, "SELECT 1")
				if stmt != nil {
					stmt.Close()
				}

				return err
			},
		},
		{
			name: "DB.PrepareContext",
			run: func(db *DB, mock sqlmock.Sqlmock, ctx context.Context) error {
				mock.ExpectPrepare("SELECT 1")

				stmt, err := db.PrepareContext(ctx, "SELECT 1")
				if stmt != nil {
					stmt.Close()
				}

				return err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := getDB(t, logging.DEBUG)
			defer db.DB.Close()

			setupMetrics(t, db, gomock.Any())

			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			err := tc.run(db, mock, ctx)

			require.ErrorIs(t, err, context.Canceled)
		})
	}
}

type txSelectUser struct {
	ID    int
	Name  string
	Image string `db:"image_url"`
}

type txSelectCase struct {
	name      string
	ctx       context.Context
	query     string
	args      []any
	data      any
	setupMock func(sqlmock.Sqlmock)
	want      any
	logs      string
	errLogs   string
}

func TestTx_Select(t *testing.T) {
	for _, tc := range txSelectCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			var out string

			errOut := testutil.StderrOutputForFunc(func() {
				out = testutil.StdoutOutputForFunc(func() {
					db, mock := getDB(t, logging.DEBUG)
					defer db.DB.Close()

					tx := getTransaction(db, mock)
					tc.setupMock(mock)

					tx.Select(tc.ctx, tc.data, tc.query, tc.args...)

					require.NoError(t, mock.ExpectationsWereMet())
				})
			})

			assert.Equal(t, tc.want, tc.data)
			assert.Contains(t, out, tc.logs)
			assert.Contains(t, errOut, tc.errLogs)
		})
	}
}

func txSelectCases(t *testing.T) []txSelectCase {
	t.Helper()

	type user = txSelectUser

	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	userRows := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "name", "image_url"}).
			AddRow(1, "Vikash", "http://via.placeholder.com/150").
			AddRow(2, "Umang", "http://via.placeholder.com/200")
	}

	return []txSelectCase{
		{
			name:  "slice of single column",
			ctx:   t.Context(),
			query: "select id from users",
			data:  &[]int{},
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("select id from users").
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2))
			},
			want: &[]int{1, 2},
			logs: "TxQueryContext select id from users",
		},
		{
			name:      "slice of structs",
			ctx:       t.Context(),
			query:     "select * from users",
			data:      &[]user{},
			setupMock: func(mock sqlmock.Sqlmock) { mock.ExpectQuery("select * from users").WillReturnRows(userRows()) },
			want: &[]user{
				{ID: 1, Name: "Vikash", Image: "http://via.placeholder.com/150"},
				{ID: 2, Name: "Umang", Image: "http://via.placeholder.com/200"},
			},
			logs: "TxQueryContext select * from users",
		},
		{
			name:  "single struct",
			ctx:   t.Context(),
			query: "select * from users where id = ?",
			args:  []any{1},
			data:  &user{},
			setupMock: func(mock sqlmock.Sqlmock) {
				mock.ExpectQuery("select * from users where id = ?").WithArgs(1).
					WillReturnRows(sqlmock.NewRows([]string{"id", "name", "image_url"}).
						AddRow(1, "Vikash", "http://via.placeholder.com/150"))
			},
			want: &user{ID: 1, Name: "Vikash", Image: "http://via.placeholder.com/150"},
			logs: "TxQueryContext select * from users where id = ?",
		},
		{
			name:      "data is not a pointer",
			ctx:       t.Context(),
			query:     "select * from users",
			data:      user{},
			setupMock: func(sqlmock.Sqlmock) {},
			want:      user{},
			errLogs:   "we did not get a pointer. data is not settable.",
		},
		{
			name:      "context already done",
			ctx:       canceled,
			query:     "select id from users",
			data:      &[]int{},
			setupMock: func(sqlmock.Sqlmock) {},
			want:      &[]int{},
		},
		{
			name:      "query error",
			ctx:       t.Context(),
			query:     "select id from users",
			data:      &[]int{},
			setupMock: func(mock sqlmock.Sqlmock) { mock.ExpectQuery("select id from users").WillReturnError(errDB) },
			want:      &[]int{},
			errLogs:   "error running query: DB error",
		},
	}
}

func TestTx_Exec_SafeWithNilMetrics(t *testing.T) {
	db, mock := getDB(t, logging.INFO)
	defer db.DB.Close()

	db.metrics = nil

	mock.ExpectBegin()

	tx, err := db.Begin()
	require.NoError(t, err)

	mock.ExpectExec("INSERT INTO users VALUES(.*)").
		WillReturnResult(sqlmock.NewResult(1, 1))

	assert.NotPanics(t, func() {
		_, err = tx.Exec("INSERT INTO users VALUES(.*)", 1, "test")
	}, "Tx.Exec should NOT panic when metrics are nil")

	assert.NoError(t, err)
}

// --- Utility tests ---

func TestPrettyPrint(t *testing.T) {
	b := make([]byte, 0)
	w := bytes.NewBuffer(b)
	l := &Log{
		Type:     "Query",
		Query:    "SELECT 2 + 2",
		Duration: 12912,
	}

	l.PrettyPrint(w)

	assert.Equal(t,
		"\u001B[38;5;8mQuery                            "+
			"\u001B[38;5;24mSQL   \u001B[0m    12912\u001B[38;5;8mµs\u001B[0m SELECT 2 + 2\n",
		w.String())
}

func TestGetOperationType(t *testing.T) {
	tests := []struct {
		query    string
		expected string
	}{
		{"SELECT * FROM users", "SELECT"},
		{"  SELECT * FROM users", "SELECT"},
		{"  INSERT INTO users", "INSERT"},
		{"UPDATE users SET name = ?", "UPDATE"},
		{"DELETE FROM users", "DELETE"},
		{"", ""},
		{"   ", ""},
	}

	for _, tc := range tests {
		assert.Equal(t, tc.expected, getOperationType(tc.query))
	}
}

func TestClean(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"", ""},
		{"  SELECT  ", "SELECT"},
		{"SELECT   *   FROM   users", "SELECT * FROM users"},
	}

	for _, tc := range tests {
		assert.Equal(t, tc.expected, clean(tc.input))
	}
}
