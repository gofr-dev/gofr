package requestlog

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func Test_ColorForStatusCode(t *testing.T) {
	testCases := []struct {
		desc   string
		code   int
		expOut int
	}{
		{desc: "200 OK", code: 200, expOut: 34},
		{desc: "201 Created", code: 201, expOut: 34},
		{desc: "400 Bad Request", code: 400, expOut: 220},
		{desc: "409 Conflict", code: 409, expOut: 220},
		{desc: "500 Internal Srv Error", code: 500, expOut: 202},
		{desc: "unknown status code", code: 0, expOut: 0},
	}

	for _, tc := range testCases {
		out := colorForStatusCode(tc.code)

		assert.Equal(t, tc.expOut, out)
	}
}

// Test_LoggingContract_ColorForStatusCodeBoundaries pins every boundary of the
// status -> color mapping used by PrettyPrint.
func Test_LoggingContract_ColorForStatusCodeBoundaries(t *testing.T) {
	tests := []struct {
		status int
		want   int
	}{
		{0, 0}, {100, 0}, {199, 0},
		{200, 34}, {299, 34},
		{300, 0}, {399, 0},
		{400, 220}, {499, 220},
		{500, 202}, {599, 202},
		{600, 0}, {-1, 0},
	}

	for _, tc := range tests {
		t.Run(fmt.Sprintf("status_%d", tc.status), func(t *testing.T) {
			assert.Equal(t, tc.want, colorForStatusCode(tc.status))
		})
	}
}
