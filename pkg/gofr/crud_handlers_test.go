package gofr

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/container"
	gofrSql "gofr.dev/pkg/gofr/datasource/sql"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/testutil"
)

var (
	errSQLScan = errors.New("sql: Scan error on column index 0, name \"id\": converting driver.Value type string " +
		"(\"as\") to a int: invalid syntax")

	errMock = errors.New("mock error")
)

func createTestContext(method, path, id string, body []byte, cont *container.Container) *Context {
	return createTestContextWithKey(method, path, "id", id, body, cont)
}

// createTestContextWithKey builds a request whose path variable is named key, the way the router
// names it after the entity's primary key (for example "book_id").
func createTestContextWithKey(method, path, key, id string, body []byte, cont *container.Container) *Context {
	testReq := httptest.NewRequestWithContext(context.Background(), method, path+"/"+id, bytes.NewBuffer(body))
	testReq = mux.SetURLVars(testReq, map[string]string{key: id})
	testReq.Header.Set("Content-Type", "application/json")
	gofrReq := gofrHTTP.NewRequest(testReq)

	return newContext(gofrHTTP.NewResponder(httptest.NewRecorder(), method), gofrReq, cont)
}

type userEntity struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	IsEmployed bool   `json:"isEmployed"`
}

func (*userEntity) TableName() string {
	return "user"
}

func (*userEntity) RestPath() string {
	return "users"
}

func Test_scanEntity(t *testing.T) {
	var invalidObject int

	type invalidTagEntity struct {
		ID int `sql:"bogus"`
	}

	type userTestEntity struct {
		ID   int    `sql:"auto_increment"`
		Name string `sql:"not_null"`
	}

	tests := []struct {
		desc  string
		input any
		resp  *entity
		err   error
	}{
		{
			desc:  "success case (default)",
			input: &userTestEntity{},
			resp: &entity{
				name:       "userTestEntity",
				entityType: reflect.TypeOf(userTestEntity{}),
				primaryKey: "id",
				tableName:  "user_test_entity",
				restPath:   "usertestentity",
				constraints: map[string]gofrSql.FieldConstraints{"id": {AutoIncrement: true, NotNull: false},
					"name": {AutoIncrement: false, NotNull: true},
				},
			},
			err: nil,
		},
		{
			desc:  "success case (custom)",
			input: &userEntity{},
			resp: &entity{
				name:       "userEntity",
				entityType: reflect.TypeOf(userEntity{}),
				primaryKey: "id",
				tableName:  "user",
				restPath:   "users",
				constraints: map[string]gofrSql.FieldConstraints{"id": {AutoIncrement: false, NotNull: false},
					"is_employed": {AutoIncrement: false, NotNull: false}, "name": {AutoIncrement: false, NotNull: false}},
			},
			err: nil,
		},
		{
			desc:  "invalid sql tag",
			input: &invalidTagEntity{},
			resp:  nil,
			err:   fmt.Errorf("%w: %s", errInvalidSQLTag, "bogus"),
		},
		{
			desc:  "invalid object",
			input: &invalidObject,
			resp:  nil,
			err:   errInvalidObject,
		},
		{
			desc:  "invalid object type",
			input: userEntity{},
			resp:  nil,
			err:   fmt.Errorf("failed to register routes for 'userEntity' struct, %w", errNonPointerObject),
		},
	}

	for i, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			resp, err := scanEntity(tc.input)

			assert.Equal(t, tc.resp, resp, "TEST[%d], Failed.\n%s", i, tc.desc)

			assert.Equal(t, tc.err, err, "TEST[%d], Failed.\n%s", i, tc.desc)
		})
	}
}

type mockTableName struct {
	tableName string
}

func (m *mockTableName) TableName() string {
	return m.tableName
}

func Test_getTableName(t *testing.T) {
	tests := []struct {
		name       string
		object     any
		structName string
		want       string
	}{
		{
			name:       "Test with TableNameOverrider interface",
			object:     &mockTableName{tableName: "custom_table"},
			structName: "mockTableName",
			want:       "custom_table",
		},
		{
			name:       "Test without TableNameOverrider interface",
			object:     &struct{}{},
			structName: "TestStruct",
			want:       "test_struct",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getTableName(tt.object, tt.structName)
			assert.Equal(t, tt.want, got)
		})
	}
}

type mockRestPath struct {
	restPath string
}

func (m *mockRestPath) RestPath() string {
	return m.restPath
}

func Test_getRestPath(t *testing.T) {
	tests := []struct {
		name       string
		object     any
		structName string
		want       string
	}{
		{
			name:       "Test with RestPathOverrider interface",
			object:     &mockRestPath{restPath: "custom_path"},
			structName: "mockRestPath",
			want:       "custom_path",
		},
		{
			name:       "Test without RestPathOverrider interface - with lower case transformation",
			object:     &struct{}{},
			structName: "TestStruct",
			want:       "teststruct",
		},
		{
			name:       "Test without RestPathOverrider interface",
			object:     &struct{}{},
			structName: "test_struct",
			want:       "test_struct",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getRestPath(tt.object, tt.structName)
			assert.Equal(t, tt.want, got)
		})
	}
}

func Test_CreateHandler(t *testing.T) {
	e := entity{
		name:       "userEntity",
		entityType: reflect.TypeOf(userEntity{}),
		primaryKey: "id",
		tableName:  "user_entity",
	}

	tests := []struct {
		desc          string
		dialect       string
		reqBody       []byte
		id            int
		mockErr       error
		expectedQuery string
		expectedResp  any
		expectedErr   error
	}{
		{
			desc:          "success case",
			dialect:       "mysql",
			reqBody:       []byte(`{"id":1,"name":"goFr","isEmployed":true}`),
			id:            1,
			mockErr:       nil,
			expectedQuery: "INSERT INTO `user_entity` (`id`, `name`, `is_employed`) VALUES (?, ?, ?)",
			expectedResp:  "userEntity successfully created with id: 1",
			expectedErr:   nil,
		},
		{
			desc:          "success case",
			dialect:       "postgres",
			reqBody:       []byte(`{"id":1,"name":"goFr","isEmployed":true}`),
			id:            1,
			mockErr:       nil,
			expectedQuery: `INSERT INTO "user_entity" ("id", "name", "is_employed") VALUES ($1, $2, $3)`,
			expectedResp:  "userEntity successfully created with id: 1",
			expectedErr:   nil,
		},
		{
			desc:          "bind error",
			dialect:       "any-other-dialect",
			reqBody:       []byte(`{"id":"2"}`),
			id:            2,
			mockErr:       nil,
			expectedQuery: "",
			expectedResp:  nil,
			expectedErr:   &json.UnmarshalTypeError{Value: "string", Offset: 9, Struct: "userEntity", Field: "id"},
		},
	}

	for i, tc := range tests {
		t.Run(tc.dialect+" "+tc.desc, func(t *testing.T) {
			c, mocks := container.NewMockContainer(t)

			ctrl := gomock.NewController(t)
			mockMetrics := gofrSql.NewMockMetrics(ctrl)

			ctx := createTestContext(http.MethodPost, "/users", "", tc.reqBody, c)

			mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "app_sql_stats", gomock.Any(),
				"hostname", gomock.Any(), "database", gomock.Any(), "type", "INSERT").MaxTimes(2)

			if tc.expectedErr == nil {
				mocks.SQL.ExpectDialect().WillReturnString(tc.dialect)
			}

			if tc.expectedQuery != "" {
				mocks.SQL.ExpectExec(tc.expectedQuery).WithArgs(tc.id, "goFr", true).WillReturnResult(mocks.SQL.NewResult(10, 1))
			}

			resp, err := e.Create(ctx)

			assert.Equal(t, tc.expectedResp, resp, "TEST[%d], Failed.\n%s", i, tc.desc)

			if tc.expectedErr != nil {
				var target *json.UnmarshalTypeError
				assert.ErrorAs(t, err, &target, "TEST[%d], Failed.\n%s", i, tc.desc)
			} else {
				assert.NoError(t, err, "TEST[%d], Failed.\n%s", i, tc.desc)
			}
		})
	}
}

func Test_GetAllHandler(t *testing.T) {
	e := entity{
		name:       "userEntity",
		entityType: reflect.TypeOf(userEntity{}),
		primaryKey: "id",
		tableName:  "user_entity",
	}

	dialectCases := []struct {
		dialect       string
		expectedQuery string
	}{
		{
			dialect:       "mysql",
			expectedQuery: "SELECT * FROM `user_entity`",
		},
		{
			dialect:       "postgres",
			expectedQuery: `SELECT * FROM "user_entity"`,
		},
	}

	type testCase struct {
		desc         string
		mockResp     *sqlmock.Rows
		mockErr      error
		expectedResp any
		expectedErr  error
	}

	for _, dc := range dialectCases {
		tests := []testCase{
			{
				desc:     "success case",
				mockResp: sqlmock.NewRows([]string{"id", "name", "is_employed"}).AddRow(1, "John Doe", true).AddRow(2, "Jane Doe", false),
				mockErr:  nil,
				expectedResp: []any{&userEntity{ID: 1, Name: "John Doe", IsEmployed: true},
					&userEntity{ID: 2, Name: "Jane Doe", IsEmployed: false}},
				expectedErr: nil,
			},
			{
				desc:         "error retrieving rows",
				mockResp:     sqlmock.NewRows([]string{"id", "name", "is_employed"}),
				mockErr:      errMock,
				expectedResp: nil,
				expectedErr:  errMock,
			},
			{
				desc:         "error scanning rows",
				mockResp:     sqlmock.NewRows([]string{"id", "name", "is_employed"}).AddRow("as", "", false),
				mockErr:      nil,
				expectedResp: nil,
				expectedErr:  errSQLScan,
			},
			{
				desc:         "error retrieving rows",
				mockResp:     sqlmock.NewRows([]string{"id", "name", "is_employed"}),
				mockErr:      errTest,
				expectedResp: nil,
				expectedErr:  errTest,
			},
		}
		for i, tc := range tests {
			t.Run(dc.dialect+" "+tc.desc, func(t *testing.T) {
				c := container.NewContainer(nil)
				db, mock, _ := gofrSql.NewSQLMocksWithConfig(t, &gofrSql.DBConfig{Dialect: dc.dialect})
				c.SQL = db

				defer db.Close()

				ctx := createTestContext(http.MethodGet, "/users", "", nil, c)

				mock.ExpectQuery(dc.expectedQuery).WillReturnRows(tc.mockResp).WillReturnError(tc.mockErr)

				resp, err := e.GetAll(ctx)

				assert.Equal(t, tc.expectedResp, resp, "Failed.\n%s", tc.desc)

				if tc.expectedErr != nil {
					require.ErrorContainsf(t, err, tc.expectedErr.Error(), "TEST[%d], Failed.\n%s", i, tc.desc)
				} else {
					require.NoError(t, err, "TEST[%d], Failed.\n%s", i, tc.desc)
				}
			})
		}
	}
}

func Test_GetHandler(t *testing.T) {
	e := entity{
		name:       "userEntity",
		entityType: reflect.TypeOf(userEntity{}),
		primaryKey: "id",
		tableName:  "user_entity",
	}

	dialectCases := []struct {
		dialect       string
		expectedQuery string
	}{
		{
			dialect:       "mysql",
			expectedQuery: "SELECT * FROM `user_entity` WHERE `id`=?",
		},
		{
			dialect:       "postgres",
			expectedQuery: `SELECT * FROM "user_entity" WHERE "id"=$1`,
		},
	}

	type testCase struct {
		desc         string
		id           string
		mockRow      *sqlmock.Rows
		mockErr      error
		expectedResp any
		expectedErr  error
	}

	for _, dc := range dialectCases {
		testCases := []testCase{
			{
				desc:         "success case",
				id:           "1",
				mockRow:      sqlmock.NewRows([]string{"id", "name", "is_employed"}).AddRow(1, "John Doe", true),
				mockErr:      nil,
				expectedResp: &userEntity{ID: 1, Name: "John Doe", IsEmployed: true},
				expectedErr:  nil,
			},
			{
				desc:         "no rows found",
				id:           "2",
				mockRow:      sqlmock.NewRows(nil),
				mockErr:      nil,
				expectedResp: nil,
				expectedErr:  gofrHTTP.ErrorEntityNotFound{Name: "id", Value: "2"},
			},
			{
				desc:         "error scanning rows",
				id:           "3",
				mockRow:      sqlmock.NewRows([]string{"id", "name", "is_employed"}).AddRow("as", "", false),
				mockErr:      nil,
				expectedResp: nil,
				expectedErr:  errSQLScan,
			},
		}

		for _, tc := range testCases {
			t.Run(dc.dialect+" "+tc.desc, func(t *testing.T) {
				c := container.NewContainer(nil)
				db, mock, _ := gofrSql.NewSQLMocksWithConfig(t, &gofrSql.DBConfig{Dialect: dc.dialect})
				c.SQL = db

				defer db.Close()

				ctx := createTestContext(http.MethodGet, "/user", tc.id, nil, c)

				mock.ExpectQuery(dc.expectedQuery).WithArgs(tc.id).WillReturnRows(tc.mockRow).WillReturnError(tc.mockErr)

				resp, err := e.Get(ctx)

				assert.Equal(t, tc.expectedResp, resp, "Failed.\n%s", tc.desc)

				if tc.expectedErr != nil {
					require.ErrorContainsf(t, err, tc.expectedErr.Error(), "Failed.\n%s", tc.desc)
				} else {
					require.NoError(t, err, "Failed.\n%s", tc.desc)
				}
			})
		}
	}
}

func Test_UpdateHandler(t *testing.T) {
	c := container.NewContainer(nil)

	e := entity{
		name:       "userEntity",
		entityType: reflect.TypeOf(userEntity{}),
		primaryKey: "id",
		tableName:  "user_entity",
	}

	dialectCases := []struct {
		dialect       string
		expectedQuery string
	}{
		{
			dialect:       "mysql",
			expectedQuery: "UPDATE `user_entity` SET `name`=?, `is_employed`=? WHERE `id`=?",
		},
		{
			dialect:       "postgres",
			expectedQuery: `UPDATE "user_entity" SET "name"=$1, "is_employed"=$2 WHERE "id"=$3`,
		},
	}

	type testCase struct {
		desc         string
		id           string
		reqBody      []byte
		mockErr      error
		expectedResp any
		expectedErr  error
	}

	for _, dc := range dialectCases {
		tests := []testCase{
			{
				desc:         "success case",
				id:           "1",
				reqBody:      []byte(`{"id":1,"name":"goFr","isEmployed":true}`),
				mockErr:      nil,
				expectedResp: "userEntity successfully updated with id: 1",
				expectedErr:  nil,
			},
			{
				desc:         "bind error",
				id:           "2",
				reqBody:      []byte(`{"id":"2"}`),
				mockErr:      nil,
				expectedResp: nil,
				expectedErr:  &json.UnmarshalTypeError{Value: "string", Offset: 9, Struct: "user", Field: "id"},
			},
			{
				desc:         "error From DB",
				id:           "3",
				reqBody:      []byte(`{"id":3,"name":"goFr","isEmployed":false}`),
				mockErr:      sqlmock.ErrCancelled,
				expectedResp: nil,
				expectedErr:  sqlmock.ErrCancelled,
			},
		}

		db, mock, _ := gofrSql.NewSQLMocksWithConfig(t, &gofrSql.DBConfig{Dialect: dc.dialect})
		c.SQL = db

		for i, tc := range tests {
			t.Run(dc.dialect+" "+tc.desc, func(t *testing.T) {
				ctx := createTestContext(http.MethodPut, "/user", tc.id, tc.reqBody, c)

				mock.ExpectExec(dc.expectedQuery).WithArgs("goFr", true, tc.id).
					WillReturnResult(sqlmock.NewResult(1, 1)).WillReturnError(nil)

				resp, err := e.Update(ctx)

				assert.Equal(t, tc.expectedResp, resp, "TEST[%d], Failed.\n%s", i, tc.desc)

				if tc.expectedErr == nil {
					assert.NoError(t, err, "TEST[%d], Failed.\n%s", i, tc.desc)

					return
				}

				// The cases mix a *json.UnmarshalTypeError and an errors.New sentinel, so the check is on the
				// error's dynamic type (what assert.IsType compared), not on identity.
				assert.Equal(t, reflect.TypeOf(tc.expectedErr), reflect.TypeOf(err), "TEST[%d], Failed.\n%s", i, tc.desc)
			})
		}

		t.Cleanup(func() {
			db.Close()
		})
	}
}

type updateDialectCase struct {
	dialect     string
	updateQuery string
	selectQuery string
}

func updateDialectCases() []updateDialectCase {
	return []updateDialectCase{
		{
			dialect:     "mysql",
			updateQuery: "UPDATE `user_entity` SET `name`=?, `is_employed`=? WHERE `id`=?",
			selectQuery: "SELECT * FROM `user_entity` WHERE `id`=?",
		},
		{
			dialect:     "postgres",
			updateQuery: `UPDATE "user_entity" SET "name"=$1, "is_employed"=$2 WHERE "id"=$3`,
			selectQuery: `SELECT * FROM "user_entity" WHERE "id"=$1`,
		},
	}
}

func Test_UpdateHandler_RowsAffected(t *testing.T) {
	e := entity{
		name:       "userEntity",
		entityType: reflect.TypeOf(userEntity{}),
		primaryKey: "id",
		tableName:  "user_entity",
	}

	dialectCases := updateDialectCases()

	const (
		id      = "42"
		reqBody = `{"id":42,"name":"goFr","isEmployed":true}`
		success = "userEntity successfully updated with id: 42"
	)

	type testCase struct {
		desc         string
		setup        func(mock sqlmock.Sqlmock, updateQuery, selectQuery string)
		expectedResp any
		expectedErr  error
	}

	tests := []testCase{
		{
			desc: "missing id returns 404",
			setup: func(mock sqlmock.Sqlmock, updateQuery, selectQuery string) {
				mock.ExpectExec(updateQuery).WithArgs("goFr", true, id).WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectQuery(selectQuery).WithArgs(id).WillReturnRows(sqlmock.NewRows(nil))
			},
			expectedErr: gofrHTTP.ErrorEntityNotFound{Name: "id", Value: id},
		},
		{
			desc: "RowsAffected error is returned",
			setup: func(mock sqlmock.Sqlmock, updateQuery, _ string) {
				mock.ExpectExec(updateQuery).WithArgs("goFr", true, id).WillReturnResult(sqlmock.NewErrorResult(errTest))
			},
			expectedErr: errTest,
		},
		{
			desc: "lookup error is returned, not 404",
			setup: func(mock sqlmock.Sqlmock, updateQuery, selectQuery string) {
				mock.ExpectExec(updateQuery).WithArgs("goFr", true, id).WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectQuery(selectQuery).WithArgs(id).WillReturnError(errTest)
			},
			expectedErr: errTest,
		},
		{
			desc: "row error during lookup is returned, not 404",
			setup: func(mock sqlmock.Sqlmock, updateQuery, selectQuery string) {
				mock.ExpectExec(updateQuery).WithArgs("goFr", true, id).WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectQuery(selectQuery).WithArgs(id).
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(42).RowError(0, errTest))
			},
			expectedErr: errTest,
		},
		{
			// MySQL reports changed rows, so a PUT that sends the current values reports 0 for an existing row.
			desc: "unchanged values on an existing row still succeed",
			setup: func(mock sqlmock.Sqlmock, updateQuery, selectQuery string) {
				mock.ExpectExec(updateQuery).WithArgs("goFr", true, id).WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectQuery(selectQuery).WithArgs(id).
					WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))
			},
			expectedResp: success,
		},
		{
			desc: "one row affected skips the lookup",
			setup: func(mock sqlmock.Sqlmock, updateQuery, _ string) {
				mock.ExpectExec(updateQuery).WithArgs("goFr", true, id).WillReturnResult(sqlmock.NewResult(0, 1))
			},
			expectedResp: success,
		},
	}

	for _, dc := range dialectCases {
		for _, tc := range tests {
			t.Run(dc.dialect+" "+tc.desc, func(t *testing.T) {
				c := container.NewContainer(nil)
				db, mock, _ := gofrSql.NewSQLMocksWithConfig(t, &gofrSql.DBConfig{Dialect: dc.dialect})
				c.SQL = db

				defer db.Close()

				tc.setup(mock, dc.updateQuery, dc.selectQuery)

				ctx := createTestContext(http.MethodPut, "/user", id, []byte(reqBody), c)

				resp, err := e.Update(ctx)

				assert.Equal(t, tc.expectedResp, resp)

				if tc.expectedErr != nil {
					require.ErrorIs(t, err, tc.expectedErr)
				} else {
					require.NoError(t, err)
				}

				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	}
}

func Test_DeleteHandler(t *testing.T) {
	c, mocks := container.NewMockContainer(t)

	e := entity{
		name:       "userEntity",
		entityType: nil,
		primaryKey: "id",
		tableName:  "user_entity",
	}

	dialectCases := []struct {
		dialect       string
		expectedQuery string
	}{
		{
			dialect:       "mysql",
			expectedQuery: "DELETE FROM `user_entity` WHERE `id`=?",
		},
		{
			dialect:       "postgres",
			expectedQuery: `DELETE FROM "user_entity" WHERE "id"=$1`,
		},
	}

	type testCase struct {
		desc         string
		id           string
		mockResp     driver.Result
		mockErr      error
		expectedErr  error
		expectedResp any
	}

	for _, dc := range dialectCases {
		tests := []testCase{
			{
				desc:         "success case",
				id:           "1",
				mockResp:     sqlmock.NewResult(1, 1),
				mockErr:      nil,
				expectedErr:  nil,
				expectedResp: "userEntity successfully deleted with id: 1",
			},
			{
				desc:         "SQL error case",
				id:           "2",
				mockResp:     nil,
				mockErr:      errTest,
				expectedErr:  errTest,
				expectedResp: nil,
			},
			{
				desc:         "no rows affected",
				id:           "3",
				mockResp:     sqlmock.NewResult(0, 0),
				mockErr:      nil,
				expectedErr:  gofrHTTP.ErrorEntityNotFound{Name: "id", Value: "3"},
				expectedResp: nil,
			},
			{
				desc:         "rows affected error",
				id:           "4",
				mockResp:     sqlmock.NewErrorResult(errTest),
				mockErr:      nil,
				expectedErr:  errTest,
				expectedResp: nil,
			},
		}
		for i, tc := range tests {
			t.Run(dc.dialect+" "+tc.desc, func(t *testing.T) {
				ctx := createTestContext(http.MethodDelete, "/user", tc.id, nil, c)

				mocks.SQL.ExpectDialect().WillReturnString(dc.dialect)
				mocks.SQL.ExpectExec(dc.expectedQuery).WithArgs(tc.id).WillReturnResult(tc.mockResp).WillReturnError(tc.mockErr)

				resp, err := e.Delete(ctx)

				assert.Equal(t, tc.expectedResp, resp, "TEST[%d], Failed.\n%s", i, tc.desc)

				assert.Equal(t, tc.expectedErr, err, "TEST[%d], Failed.\n%s", i, tc.desc)
			})
		}
	}
}

type autoIncrementEntity struct {
	ID   int    `json:"id" sql:"auto_increment"`
	Name string `json:"name" sql:"not_null"`
}

type requiredMetaEntity struct {
	ID   int `json:"id"`
	Meta any `json:"meta" sql:"not_null"`
}

type bookEntity struct {
	BookID int    `json:"book_id"`
	Title  string `json:"title"`
}

// A primary key not named ID is routed as /{rest_path}/{book_id}, so Get and Delete must read that
// path variable rather than "id", and a missing row is a 404.
func Test_GetDeleteHandler_NonIDPrimaryKey(t *testing.T) {
	e := entity{name: "bookEntity", entityType: reflect.TypeOf(bookEntity{}), primaryKey: "book_id", tableName: "book_entity"}

	tests := []struct {
		desc    string
		method  string
		id      string
		mock    func(mock sqlmock.Sqlmock, id string)
		call    func(e *entity, c *Context) (any, error)
		expResp any
		expErr  error
	}{
		{desc: "get existing row", method: http.MethodGet, id: "7",
			mock: func(mock sqlmock.Sqlmock, id string) {
				mock.ExpectQuery("SELECT * FROM `book_entity` WHERE `book_id`=?").WithArgs(id).
					WillReturnRows(sqlmock.NewRows([]string{"book_id", "title"}).AddRow(7, "dune"))
			},
			call: (*entity).Get, expResp: &bookEntity{BookID: 7, Title: "dune"}},
		{desc: "get missing row is a 404", method: http.MethodGet, id: "8",
			mock: func(mock sqlmock.Sqlmock, id string) {
				mock.ExpectQuery("SELECT * FROM `book_entity` WHERE `book_id`=?").WithArgs(id).WillReturnRows(sqlmock.NewRows(nil))
			},
			call: (*entity).Get, expErr: gofrHTTP.ErrorEntityNotFound{Name: "book_id", Value: "8"}},
		{desc: "delete existing row", method: http.MethodDelete, id: "7",
			mock: func(mock sqlmock.Sqlmock, id string) {
				mock.ExpectExec("DELETE FROM `book_entity` WHERE `book_id`=?").WithArgs(id).WillReturnResult(sqlmock.NewResult(0, 1))
			},
			call: (*entity).Delete, expResp: "bookEntity successfully deleted with id: 7"},
		{desc: "delete missing row is a 404", method: http.MethodDelete, id: "8",
			mock: func(mock sqlmock.Sqlmock, id string) {
				mock.ExpectExec("DELETE FROM `book_entity` WHERE `book_id`=?").WithArgs(id).WillReturnResult(sqlmock.NewResult(0, 0))
			},
			call: (*entity).Delete, expErr: gofrHTTP.ErrorEntityNotFound{Name: "book_id", Value: "8"}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			c := container.NewContainer(nil)
			db, mock, _ := gofrSql.NewSQLMocksWithConfig(t, &gofrSql.DBConfig{Dialect: "mysql"})
			c.SQL = db

			defer db.Close()

			tc.mock(mock, tc.id)

			resp, err := tc.call(&e, createTestContextWithKey(tc.method, "/books", "book_id", tc.id, nil, c))

			assert.Equal(t, tc.expResp, resp)
			assert.Equal(t, tc.expErr, err)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func Test_CreateHandler_AutoIncrementAndErrors(t *testing.T) {
	const insertQuery = "INSERT INTO `auto_increment_entity` (`name`) VALUES (?)"

	tests := []struct {
		desc       string
		object     any
		reqBody    []byte
		setupMocks func(m *container.Mocks)
		expResp    any
		expErr     string
	}{
		{
			desc:    "auto increment id is read from the result",
			object:  &autoIncrementEntity{},
			reqBody: []byte(`{"name":"goFr"}`),
			setupMocks: func(m *container.Mocks) {
				m.SQL.ExpectDialect().WillReturnString("mysql")
				m.SQL.ExpectExec(insertQuery).WithArgs("goFr").WillReturnResult(sqlmock.NewResult(10, 1))
			},
			expResp: "autoIncrementEntity successfully created with id: 10",
		},
		{
			desc:    "last insert id error",
			object:  &autoIncrementEntity{},
			reqBody: []byte(`{"name":"goFr"}`),
			setupMocks: func(m *container.Mocks) {
				m.SQL.ExpectDialect().WillReturnString("mysql")
				m.SQL.ExpectExec(insertQuery).WithArgs("goFr").WillReturnResult(sqlmock.NewErrorResult(errMock))
			},
			expErr: errMock.Error(),
		},
		{
			desc:    "exec error",
			object:  &autoIncrementEntity{},
			reqBody: []byte(`{"name":"goFr"}`),
			setupMocks: func(m *container.Mocks) {
				m.SQL.ExpectDialect().WillReturnString("mysql")
				m.SQL.ExpectExec(insertQuery).WithArgs("goFr").WillReturnError(errMock)
			},
			expErr: errMock.Error(),
		},
		{
			desc:    "not null string left empty",
			object:  &autoIncrementEntity{},
			reqBody: []byte(`{"name":""}`),
			setupMocks: func(m *container.Mocks) {
				m.SQL.ExpectDialect().WillReturnString("mysql")
			},
			expErr: "field cannot be empty: name",
		},
		{
			desc:       "not null interface field missing",
			object:     &requiredMetaEntity{},
			reqBody:    []byte(`{"id":1}`),
			setupMocks: func(*container.Mocks) {},
			expErr:     fmt.Sprintf("%v: meta", errFieldCannotBeNull),
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			e, err := scanEntity(tc.object)
			require.NoError(t, err)

			c, mocks := container.NewMockContainer(t)
			tc.setupMocks(mocks)

			ctx := createTestContext(http.MethodPost, "/"+e.restPath, "", tc.reqBody, c)

			resp, err := e.Create(ctx)

			assert.Equal(t, tc.expResp, resp)
			assert.Equal(t, tc.expErr, errString(err))
		})
	}
}

// errString returns the error message, or "" for a nil error, so expected errors can live in the test table.
func errString(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

// customCRUDEntity overrides every generated CRUD handler.
type customCRUDEntity struct {
	ID int `json:"id"`
}

func (*customCRUDEntity) Create(*Context) (any, error) { return "custom create", nil }
func (*customCRUDEntity) GetAll(*Context) (any, error) { return "custom getall", nil }
func (*customCRUDEntity) Get(*Context) (any, error)    { return "custom get", nil }
func (*customCRUDEntity) Update(*Context) (any, error) { return "custom update", nil }
func (*customCRUDEntity) Delete(*Context) (any, error) { return "custom delete", nil }

func Test_registerCRUDHandlers_CustomHandlers(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()

	obj := &customCRUDEntity{}

	e, err := scanEntity(obj)
	require.NoError(t, err)

	app.registerCRUDHandlers(e, obj)

	tests := []struct {
		desc    string
		method  string
		path    string
		expBody string
	}{
		{desc: "create", method: http.MethodPost, path: "/customcrudentity", expBody: "custom create"},
		{desc: "get all", method: http.MethodGet, path: "/customcrudentity", expBody: "custom getall"},
		{desc: "get", method: http.MethodGet, path: "/customcrudentity/1", expBody: "custom get"},
		{desc: "update", method: http.MethodPut, path: "/customcrudentity/1", expBody: "custom update"},
		{desc: "delete", method: http.MethodDelete, path: "/customcrudentity/1", expBody: "custom delete"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody)

			app.httpServer.router.ServeHTTP(rec, req)

			assert.Contains(t, rec.Body.String(), tc.expBody)
		})
	}
}

func Test_UpdateHandler_NotNull(t *testing.T) {
	e := entity{
		name:       "userEntity",
		entityType: reflect.TypeOf(userEntity{}),
		primaryKey: "id",
		tableName:  "user_entity",
		constraints: map[string]gofrSql.FieldConstraints{
			"id":          {NotNull: true},
			"name":        {NotNull: true},
			"is_employed": {NotNull: true},
		},
	}

	for _, body := range []string{`{}`, `{"name":"goFr"}`, `{"name":null,"isEmployed":true}`} {
		t.Run("missing or null not_null field is rejected: "+body, func(t *testing.T) {
			c, _ := container.NewMockContainer(t)

			resp, err := e.Update(createTestContext(http.MethodPut, "/users", "1", []byte(body), c))

			require.ErrorIs(t, err, errFieldCannotBeNull)
			assert.Nil(t, resp)
		})
	}

	t.Run("same field in different case is sent when any copy is non-null, whatever the map order", func(t *testing.T) {
		for range 50 {
			c, mocks := container.NewMockContainer(t)

			mocks.SQL.ExpectDialect().WillReturnString("mysql")
			mocks.SQL.ExpectExec("UPDATE `user_entity` SET `name`=?, `is_employed`=? WHERE `id`=?").
				WithArgs("x", false, "1").WillReturnResult(mocks.SQL.NewResult(0, 1))

			body := []byte(`{"Name":"x","name":null,"isEmployed":false}`)

			_, err := e.Update(createTestContext(http.MethodPut, "/users", "1", body, c))

			require.NoError(t, err)
		}
	})

	t.Run("zero values sent on purpose are saved, and the primary key may be left out", func(t *testing.T) {
		c, mocks := container.NewMockContainer(t)

		mocks.SQL.ExpectDialect().WillReturnString("mysql")
		mocks.SQL.ExpectExec("UPDATE `user_entity` SET `name`=?, `is_employed`=? WHERE `id`=?").
			WithArgs("", false, "1").WillReturnResult(mocks.SQL.NewResult(0, 1))

		resp, err := e.Update(createTestContext(http.MethodPut, "/users", "1", []byte(`{"name":"","isEmployed":false}`), c))

		require.NoError(t, err)
		assert.Equal(t, "userEntity successfully updated with id: 1", resp)
	})
}

type formUserEntity struct {
	ID   int    `form:"id"`
	Name string `form:"name"`
}

func Test_UpdateHandler_NotNull_FormBodyIsNotChecked(t *testing.T) {
	e := entity{
		name:        "formUserEntity",
		entityType:  reflect.TypeOf(formUserEntity{}),
		primaryKey:  "id",
		tableName:   "form_user_entity",
		constraints: map[string]gofrSql.FieldConstraints{"name": {NotNull: true}},
	}

	c, mocks := container.NewMockContainer(t)

	mocks.SQL.ExpectDialect().WillReturnString("mysql")
	mocks.SQL.ExpectExec("UPDATE `form_user_entity` SET `name`=? WHERE `id`=?").
		WithArgs("goFr", "1").WillReturnResult(mocks.SQL.NewResult(0, 1))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/users/1", strings.NewReader("name=goFr"))
	req = mux.SetURLVars(req, map[string]string{"id": "1"})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	ctx := newContext(gofrHTTP.NewResponder(httptest.NewRecorder(), http.MethodPut), gofrHTTP.NewRequest(req), c)

	resp, err := e.Update(ctx)

	require.NoError(t, err)
	assert.Equal(t, "formUserEntity successfully updated with id: 1", resp)
}

type scalarNotNullEntity struct {
	ID        int       `json:"id"`
	Active    bool      `json:"active"`
	CreatedAt time.Time `json:"createdAt"`
}

func Test_UpdateHandler_NotNull_DistinguishesOmittedFromZeroValues(t *testing.T) {
	e := entity{
		name:       "scalarNotNullEntity",
		entityType: reflect.TypeOf(scalarNotNullEntity{}),
		primaryKey: "id",
		tableName:  "scalar_not_null_entity",
		constraints: map[string]gofrSql.FieldConstraints{
			"active":     {NotNull: true},
			"created_at": {NotNull: true},
		},
	}

	t.Run("omitted bool is rejected even though its zero value is false", func(t *testing.T) {
		c, _ := container.NewMockContainer(t)

		resp, err := e.Update(createTestContext(http.MethodPut, "/entities", "1", []byte(`{"createdAt":"2026-01-01T00:00:00Z"}`), c))

		require.ErrorIs(t, err, errFieldCannotBeNull)
		require.ErrorContains(t, err, "active")
		assert.Nil(t, resp)
	})

	t.Run("omitted time is rejected even though its zero value is valid Go data", func(t *testing.T) {
		c, _ := container.NewMockContainer(t)

		resp, err := e.Update(createTestContext(http.MethodPut, "/entities", "1", []byte(`{"active":false}`), c))

		require.ErrorIs(t, err, errFieldCannotBeNull)
		require.ErrorContains(t, err, "created_at")
		assert.Nil(t, resp)
	})

	t.Run("sent zero values are accepted", func(t *testing.T) {
		c, mocks := container.NewMockContainer(t)

		mocks.SQL.ExpectDialect().WillReturnString("mysql")

		query := "UPDATE `scalar_not_null_entity` SET `active`=?, `created_at`=? WHERE `id`=?"
		mocks.SQL.ExpectExec(query).
			WithArgs(false, time.Time{}, "1").WillReturnResult(mocks.SQL.NewResult(0, 1))

		body := []byte(`{"active":false,"createdAt":"0001-01-01T00:00:00Z"}`)
		resp, err := e.Update(createTestContext(http.MethodPut, "/entities", "1", body, c))

		require.NoError(t, err)
		assert.Equal(t, "scalarNotNullEntity successfully updated with id: 1", resp)
	})
}
