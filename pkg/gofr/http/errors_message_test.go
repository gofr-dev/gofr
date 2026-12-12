package http

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestErrorMessages_UnchangedFromSprintf pins every Error() text to the fmt.Sprintf form it
// replaced.
func TestErrorMessages_UnchangedFromSprintf(t *testing.T) {
	assert.Equal(t, fmt.Sprintf("No entity found with %s: %s", "id", "2"),
		ErrorEntityNotFound{Name: "id", Value: "2"}.Error())
	assert.Equal(t, "No entity found with : ", ErrorEntityNotFound{}.Error())

	for _, params := range [][]string{nil, {}, {"a"}, {"a", "b", "c"}, {"a b", "", "%d"}} {
		assert.Equal(t, fmt.Sprintf("'%d' invalid parameter(s): %s", len(params), joinParams(params)),
			ErrorInvalidParam{Params: params}.Error())
		assert.Equal(t, fmt.Sprintf("'%d' missing parameter(s): %s", len(params), joinParams(params)),
			ErrorMissingParam{Params: params}.Error())
	}

	assert.Equal(t, "unsupported media type", ErrorUnsupportedMediaType{}.Error())
	assert.Equal(t, fmt.Sprintf("unsupported media type: %s", "text/%s"),
		ErrorUnsupportedMediaType{ContentType: "text/%s"}.Error())

	assert.Equal(t, fmt.Sprintf("Service unavailable due to error: %v from dependency %v", "boom", "redis"),
		ErrorServiceUnavailable{Dependency: "redis", ErrorMessage: "boom"}.Error())
	assert.Equal(t, "Service Unavailable", ErrorServiceUnavailable{Dependency: "redis"}.Error())
	assert.Equal(t, "Service Unavailable", ErrorServiceUnavailable{ErrorMessage: "boom"}.Error())
}

func joinParams(params []string) string {
	out := ""

	for i, p := range params {
		if i > 0 {
			out += ", "
		}

		out += p
	}

	return out
}
