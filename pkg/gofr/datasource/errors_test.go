package datasource

import (
	"net/http"
	"os"
	"testing"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	os.Setenv("GOFR_TELEMETRY", "false")
	m.Run()
}

func Test_ErrorDB(t *testing.T) {
	wrappedErr := errors.New("underlying error")

	tests := []struct {
		desc        string
		err         ErrorDB
		expectedMsg string
	}{
		{"wrapped error", ErrorDB{Err: wrappedErr, Message: "custom message"}.WithStack(), "custom message: underlying error"},
		{"without wrapped error", ErrorDB{Message: "custom message"}, "custom message"},
		{"no custom error message", ErrorDB{Err: wrappedErr}, "underlying error"},
	}

	for i, tc := range tests {
		require.ErrorContains(t, tc.err, tc.expectedMsg, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func TestErrorDB_StatusCode(t *testing.T) {
	dbErr := ErrorDB{Message: "custom message"}

	expectedCode := http.StatusInternalServerError

	assert.Equal(t, expectedCode, dbErr.StatusCode(), "TEST Failed.\n")
}

func TestErrorRecordNotFound_StatusCode(t *testing.T) {
	dbErr := ErrorRecordNotFound{Message: "custom message"}

	assert.Equal(t, http.StatusNotFound, dbErr.StatusCode(), "TEST Failed.\n")
}

func TestErrorDB_ZeroValue(t *testing.T) {
	var err error = ErrorDB{}

	assert.Equal(t, "database error", err.Error())
}

func TestErrorRecordNotFound_IsError(t *testing.T) {
	var err error = ErrorRecordNotFound{Message: "no such record"}

	assert.Equal(t, "no such record", err.Error())

	var zero error = ErrorRecordNotFound{}

	assert.Equal(t, "record not found", zero.Error())
}
