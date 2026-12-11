package logging

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errDiskFull = errors.New("disk full")
	errBoom     = errors.New("boom")
	errA        = errors.New("a")
	errB        = errors.New("b")
)

// fieldErr has exported fields and no MarshalJSON, so encoding/json would write
// its fields; the log must write its Error() text instead.
type fieldErr struct{ Code int }

func (e fieldErr) Error() string { return fmt.Sprintf("field error %d", e.Code) }

// jsonErr controls its own JSON and must keep it.
type jsonErr struct{}

func (jsonErr) Error() string { return "json err text" }

func (jsonErr) MarshalJSON() ([]byte, error) { return []byte(`{"custom":true}`), nil }

// ptrErr dereferences its receiver, so Error() on a typed-nil pointer panics.
type ptrErr struct{ msg string }

func (e *ptrErr) Error() string { return e.msg }

func errLine(msg string) string {
	return `{"level":"ERROR","time":"<TIME>","message":` + msg + `,"gofrVersion":"<VERSION>"}` + "\n"
}

// Test_LogWireFormat_ErrorArgIsText pins that an error argument is written as
// its Error() text. Old code stored the error as-is (in logEntry and logf) and
// encodeJSON wrote errors without exported fields as {}.
func Test_LogWireFormat_ErrorArgIsText(t *testing.T) {
	tests := []struct {
		name string
		log  func(l *logger)
		want string
	}{
		{"single error", func(l *logger) { l.Error(errDiskFull) }, `"disk full"`},
		{"error in args", func(l *logger) { l.Error("save failed:", errDiskFull) }, `["save failed:","disk full"]`},
		{"wrapped", func(l *logger) { l.Error(fmt.Errorf("open config: %w", errDiskFull)) }, `"open config: disk full"`},
		{"joined", func(l *logger) { l.Error(errors.Join(errA, errB)) }, `"a\nb"`},
		{"exported-field error", func(l *logger) { l.Error(fieldErr{Code: 7}) }, `"field error 7"`},
		{"MarshalJSON error keeps its JSON", func(l *logger) { l.Error(jsonErr{}) }, `{"custom":true}`},
		{"typed-nil pointer error", func(l *logger) { l.Error((*ptrErr)(nil)) }, `null`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := &bytes.Buffer{}
			tc.log(newBufLogger(buf))

			assert.Equal(t, errLine(tc.want), logCharNormalize(buf.String()))
		})
	}
}

// Old code: the ContextLogger path copies args (extractTraceIDAndFilterArgs) but still
// stores the error, which encodes as {}.
func TestContextLogger_ErrorArgIsText(t *testing.T) {
	buf := &bytes.Buffer{}

	cl := ContextLoggerFor(benchSpanContext(), newBufLogger(buf))
	cl.Error(errDiskFull)

	out := buf.String()
	assert.Contains(t, out, `"message":"disk full"`)
	assert.Contains(t, out, `"trace_id":"0102030405060708090a0b0c0d0e0f10"`)
}

// Old code: logEntry stores the error, written as {}.
func TestErrorEntry_ErrorIsText(t *testing.T) {
	buf := &bytes.Buffer{}

	newBufLogger(buf).ErrorEntry(errBoom)

	assert.Equal(t, errLine(`"boom"`), logCharNormalize(buf.String()))
}

// Guards the no-marker fast path, where the filtered args ARE the caller's
// variadic slice (extractTraceIDAndFilterArgs): the fix must not write into it.
func TestLogger_ErrorArgDoesNotMutateCallerSlice(t *testing.T) {
	args := []any{"x", errDiskFull}

	newBufLogger(&bytes.Buffer{}).Error(args...)

	require.Equal(t, errDiskFull, args[1])
}

// Terminal output formats with %v and is unaffected.
func TestPrettyPrint_ErrorArgUnchanged(t *testing.T) {
	buf := &bytes.Buffer{}
	l := newBufLogger(buf)
	l.isTerminal = true

	l.Error("x", errDiskFull)

	assert.Contains(t, buf.String(), "[x disk full]")
}

// panicErr panics in Error(), like datasource.ErrorDB{} with an empty Message.
type panicErr struct{ inner error }

func (e panicErr) Error() string { return e.inner.Error() }

// Old code wrote {} for it; a bare err.Error() would panic inside the logger.
// fmt.Sprint recovers, as terminal output does.
func TestLogger_PanickingErrorDoesNotPanic(t *testing.T) {
	buf := &bytes.Buffer{}

	require.NotPanics(t, func() { newBufLogger(buf).Error(panicErr{}) })
	assert.Contains(t, buf.String(), "PANIC")
}

// A multi-argument message with no error is returned as-is, without allocating.
func TestJSONMessage_NoErrorDoesNotAllocate(t *testing.T) {
	msg := any([]any{"a", 1})

	assert.Zero(t, testing.AllocsPerRun(100, func() { _ = jsonMessage(msg) }))
}
