package gofr

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func TestCron_parseSchedule_Success(t *testing.T) {
	testCases := []struct {
		desc     string
		schedule string
		expJob   *job
	}{
		{
			desc:     "success case: all wildcard",
			schedule: "* * * * * *",
			expJob: &job{
				sec:       getDefaultJobField(0, 59, 1),
				min:       getDefaultJobField(0, 59, 1),
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			schedule: "*/3 * * * *",
			expJob: &job{
				min:       getDefaultJobField(0, 59, 3),
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			schedule: "1,5,10 * * * *",
			expJob: &job{
				min:       map[int]struct{}{1: {}, 5: {}, 10: {}},
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			schedule: "*/20 3-5 * * *",
			expJob: &job{
				min:       getDefaultJobField(0, 59, 20),
				hour:      getDefaultJobField(3, 5, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			schedule: "*/20 3-5/2 * * *",
			expJob: &job{
				min:       getDefaultJobField(0, 59, 20),
				hour:      getDefaultJobField(3, 5, 2),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			schedule: "*/20 3-5/2 22 * *",
			expJob: &job{
				min:       getDefaultJobField(0, 59, 20),
				hour:      getDefaultJobField(3, 5, 2),
				day:       map[int]struct{}{22: {}},
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: map[int]struct{}{},
			},
		},
		{
			schedule: "*/20 3-5/2 22 */5 *",
			expJob: &job{
				min:       getDefaultJobField(0, 59, 20),
				hour:      getDefaultJobField(3, 5, 2),
				day:       map[int]struct{}{22: {}},
				month:     getDefaultJobField(1, 12, 5),
				dayOfWeek: map[int]struct{}{},
			},
		},
		{
			schedule: "*/20 3-5/2 * */5 4",
			expJob: &job{
				min:       getDefaultJobField(0, 59, 20),
				hour:      getDefaultJobField(3, 5, 2),
				day:       map[int]struct{}{},
				month:     getDefaultJobField(1, 12, 5),
				dayOfWeek: map[int]struct{}{4: {}},
			},
		},
		{
			desc:     "step larger than field maximum runs at min value",
			schedule: "0 */24 * * *",
			expJob: &job{
				min:       map[int]struct{}{0: {}},
				hour:      map[int]struct{}{0: {}},
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			desc:     "step equal to field range runs at min value",
			schedule: "*/60 * * * *",
			expJob: &job{
				min:       map[int]struct{}{0: {}},
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			desc:     "max int step stops before loop addition overflow",
			schedule: "30-59/9223372036854775807 * * * * *",
			expJob: &job{
				sec:       map[int]struct{}{30: {}},
				min:       getDefaultJobField(0, 59, 1),
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			desc:     "step overflowing int with range runs at range start",
			schedule: "30-59/99999999999999999999 * * * * *",
			expJob: &job{
				sec:       map[int]struct{}{30: {}},
				min:       getDefaultJobField(0, 59, 1),
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			desc:     "step overflowing int with wildcard runs at min value",
			schedule: "*/99999999999999999999 * * * * *",
			expJob: &job{
				sec:       map[int]struct{}{0: {}},
				min:       getDefaultJobField(0, 59, 1),
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
	}

	for _, tc := range testCases {
		j, err := parseSchedule(tc.schedule)

		require.NoError(t, err)
		assert.Equal(t, *tc.expJob, *j)
	}
}

func TestCron_parseSchedule_Error(t *testing.T) {
	testCases := []struct {
		desc         string
		schedules    []string
		expErrString string
	}{
		{
			desc:         "incorrect number of schedule parts: less",
			schedules:    []string{"* * * * ", "* * * * * * *"},
			expErrString: "schedule string must have five components like * * * * *",
		},
		{
			desc: "incorrect range",
			schedules: []string{
				"1-100 * * * * *",
				"1-200 * * * *",
				"* 0-30 * * *",
				"* * 0-10 * *",
				"* * 1-33 * *",
				"* * * 0-22 *",
				"* * * * 0-7",
				"* * 1-40/2 * *",
				"60 * * * *",
			},
			expErrString: "out of range",
		},
		{
			desc: "unparsable schedule parts",
			schedules: []string{
				"* * ab/2 * *",
				"* 1,2/10 * * *",
				"a b c d e",
			},
			expErrString: "unable to parse",
		},
		{
			desc: "characters after a step",
			schedules: []string{
				"*/5abc * * * *",
				"* 1-10/2abc * * *",
			},
			expErrString: "unable to parse",
		},
		{
			desc: "zero step",
			schedules: []string{
				"*/0 * * * *",
				"* 1-10/0 * * *",
				"* * 1,*/0 * *",
			},
			expErrString: "step must be greater than 0",
		},
		{
			desc: "reversed range",
			schedules: []string{
				"10-5/2 * * * *",
				"* 10-5 * * *",
			},
			expErrString: "range start 10 is greater than end 5",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			for _, s := range tc.schedules {
				j, err := parseScheduleWithTimeout(t, s)

				assert.Nil(t, j)
				require.ErrorContains(t, err, tc.expErrString)
			}
		})
	}
}

func TestCron_parseSchedule_EmptyListValue(t *testing.T) {
	testCases := []struct {
		desc     string
		schedule string
		expErr   string
	}{
		{desc: "trailing comma after a step", schedule: "*/30, * * * *", expErr: "empty value in list in */30,"},
		{desc: "trailing comma after a range step", schedule: "* 0-10/5, * * *", expErr: "empty value in list in 0-10/5,"},
		{desc: "two commas in a row", schedule: "5,,6 * * * *", expErr: "empty value in list in 5,,6"},
		{desc: "leading comma", schedule: "* * ,1 * *", expErr: "empty value in list in ,1"},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			j, err := parseScheduleWithTimeout(t, tc.schedule)

			assert.Nil(t, j)
			require.EqualError(t, err, tc.expErr)
		})
	}
}

// parseScheduleWithTimeout fails the test when parseSchedule does not return within 2 seconds, so that a
// regression to an endless loop, as a zero step used to cause, fails fast instead of hanging the whole package.
func parseScheduleWithTimeout(t *testing.T, s string) (*job, error) {
	t.Helper()

	type result struct {
		j   *job
		err error
	}

	done := make(chan result, 1)

	go func() {
		j, err := parseSchedule(s)
		done <- result{j, err}
	}()

	var res result

	select {
	case res = <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("parseSchedule(%q) did not return within 2s", s)
	}

	return res.j, res.err
}

func TestCron_parseSchedule_StepInCommaList(t *testing.T) {
	testCases := []struct {
		desc     string
		schedule string
		expJob   *job
	}{
		{
			desc:     "step inside a comma list",
			schedule: "*/30,45 * * * *",
			expJob: &job{
				min:       map[int]struct{}{0: {}, 30: {}, 45: {}},
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
		{
			desc:     "range with step inside a comma list",
			schedule: "0-10/5,30 * 1,2,3,1-15/10 * *",
			expJob: &job{
				min:       map[int]struct{}{0: {}, 5: {}, 10: {}, 30: {}},
				hour:      getDefaultJobField(0, 23, 1),
				day:       map[int]struct{}{1: {}, 2: {}, 3: {}, 11: {}},
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: map[int]struct{}{},
			},
		},
		{
			desc:     "two steps in a comma list",
			schedule: "*/15,*/20 * * * *",
			expJob: &job{
				min:       map[int]struct{}{0: {}, 15: {}, 20: {}, 30: {}, 40: {}, 45: {}},
				hour:      getDefaultJobField(0, 23, 1),
				day:       getDefaultJobField(1, 31, 1),
				month:     getDefaultJobField(1, 12, 1),
				dayOfWeek: getDefaultJobField(0, 6, 1),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			j, err := parseSchedule(tc.schedule)

			require.NoError(t, err)
			assert.Equal(t, tc.expJob, j)
		})
	}
}

func TestCron_getDefaultJobField(t *testing.T) {
	testCases := []struct {
		min         int
		max         int
		incr        int
		expOutCount int
	}{
		{1, 10, 1, 10},
		{1, 10, 2, 5},
	}

	for _, tc := range testCases {
		out := getDefaultJobField(tc.min, tc.max, tc.incr)

		assert.Len(t, out, tc.expOutCount)
	}
}

func TestCron_getTick(t *testing.T) {
	expTick := &tick{10, 20, 13, 10, 5, 5}

	tM := time.Date(2024, 5, 10, 13, 20, 10, 1, time.Local)

	tck := getTick(tM)

	assert.Equal(t, expTick, tck)
}

func TestCronTab_AddJob(t *testing.T) {
	fn := func(*Context) {}

	testCases := []struct {
		schedule string
		expErr   error
	}{
		{
			schedule: "* * * * *",
		},
		{
			schedule: "* * * *",
			expErr:   errBadScheduleFormat,
		},
	}

	// We need a mock container because NewCron now registers metrics
	mockContainer, mocks := container.NewMockContainer(t)
	// Expect metrics registration
	mocks.Metrics.EXPECT().NewHistogram("app_cron_job_duration", gomock.Any(), gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_total", gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_success", gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_failures", gomock.Any()).AnyTimes()

	// Stop() now joins the job goroutines a tick already dispatched, so a job can
	// no longer reach the metrics mock after the test returns. These AnyTimes()
	// expectations remain because the "* * * * *" job can legitimately fire at
	// second 0 of a minute *during* the test, and the count is timing-dependent.
	mocks.Metrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	c := NewCron(mockContainer)
	defer c.Stop()

	for _, tc := range testCases {
		err := c.AddJob(tc.schedule, "test-job", fn)

		assert.Equal(t, tc.expErr, err)
	}
}

func TestCronTab_runScheduled(t *testing.T) {
	j := &job{
		sec:       map[int]struct{}{1: {}},
		min:       map[int]struct{}{1: {}},
		hour:      map[int]struct{}{1: {}},
		day:       map[int]struct{}{1: {}},
		month:     map[int]struct{}{1: {}},
		dayOfWeek: map[int]struct{}{1: {}},
		name:      "test-job",
		fn:        func(*Context) { fmt.Println("hello from cron") },
	}

	// can make container nil as we are not testing the internal working of
	// dependency function as it is user defined
	// can make container nil as we are not testing the internal working of
	// dependency function as it is user defined
	mockContainer, mocks := container.NewMockContainer(t)

	// Expect metrics registration
	mocks.Metrics.EXPECT().NewHistogram("app_cron_job_duration", gomock.Any(), gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_total", gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_success", gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_failures", gomock.Any()).AnyTimes()

	// Expect metrics recording during run
	mocks.Metrics.EXPECT().IncrementCounter(gomock.Any(), "app_cron_job_total", "job", "test-job").Times(1)
	mocks.Metrics.EXPECT().IncrementCounter(gomock.Any(), "app_cron_job_success", "job", "test-job").Times(1)
	mocks.Metrics.EXPECT().RecordHistogram(gomock.Any(), "app_cron_job_duration", gomock.Any(), "job", "test-job").Times(1)

	c := NewCron(mockContainer)
	defer c.Stop()

	// Populate the job array for cron table
	c.jobs = []*job{j}

	out := testutil.StdoutOutputForFunc(func() {
		c.runScheduled(time.Date(2024, 1, 1, 1, 1, 1, 1, time.Local))

		// block the main go routine to let the cron run
		time.Sleep(100 * time.Millisecond)
	})

	assert.Contains(t, out, "hello from cron")
}

func TestJob_tick(t *testing.T) {
	tck := &tick{1, 1, 1, 1, 1, 1}

	testCases := []struct {
		desc string
		job  *job
		exp  bool
	}{
		{
			desc: "min not matching",
			job: &job{
				sec: map[int]struct{}{1: {}},
				min: map[int]struct{}{2: {}},
			},
		},
		{
			desc: "hour not matching",
			job: &job{
				min:  map[int]struct{}{1: {}},
				hour: map[int]struct{}{2: {}},
			},
		},
		{
			desc: "day not matching",
			job: &job{
				min:  map[int]struct{}{1: {}},
				hour: map[int]struct{}{1: {}},
				day:  map[int]struct{}{2: {}},
			},
		},
		{
			desc: "month not matching",
			job: &job{
				min:       map[int]struct{}{1: {}},
				hour:      map[int]struct{}{1: {}},
				day:       map[int]struct{}{1: {}},
				dayOfWeek: map[int]struct{}{1: {}},
				month:     map[int]struct{}{2: {}},
			},
		},
		{
			desc: "weekday not matching",
			job: &job{
				min:       map[int]struct{}{1: {}},
				hour:      map[int]struct{}{1: {}},
				day:       map[int]struct{}{1: {}},
				dayOfWeek: map[int]struct{}{2: {}},
			},
		},
		{
			desc: "sec not matching",
			job: &job{
				sec:       map[int]struct{}{2: {}},
				min:       map[int]struct{}{1: {}},
				hour:      map[int]struct{}{1: {}},
				day:       map[int]struct{}{1: {}},
				month:     map[int]struct{}{1: {}},
				dayOfWeek: map[int]struct{}{1: {}},
			},
		},
		{
			desc: "job scheduled on the tick",
			job: &job{
				sec:       map[int]struct{}{1: {}},
				min:       map[int]struct{}{1: {}},
				hour:      map[int]struct{}{1: {}},
				day:       map[int]struct{}{1: {}},
				month:     map[int]struct{}{1: {}},
				dayOfWeek: map[int]struct{}{1: {}},
			},
			exp: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			out := tc.job.tick(tck)

			assert.Equal(t, tc.exp, out)
		})
	}
}

func Test_noopRequest(t *testing.T) {
	noop := noopRequest{}

	assert.NotNil(t, noop.Context())
	assert.Empty(t, noop.Param(""))
	assert.Empty(t, noop.PathParam(""))
	assert.Equal(t, "gofr", noop.HostName())
	require.NoError(t, noop.Bind(nil))
	assert.Nil(t, noop.Params("test"))
}

func TestCron_parseRange(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected map[int]struct{}
		min      int
		max      int
		hasError bool
	}{
		{
			name:  "Valid Range",
			input: "1-5",
			expected: map[int]struct{}{
				1: {}, 2: {}, 3: {}, 4: {}, 5: {},
			},
			min: 1, max: 10,
			hasError: false,
		},
		{
			name:     "Out of Range",
			input:    "1-12",
			expected: nil,
			min:      1, max: 10,
			hasError: true,
		},
		{
			name:     "Invalid Input",
			input:    "a-b",
			expected: nil,
			min:      1, max: 10,
			hasError: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, err := parseRange(test.input, test.min, test.max)
			if test.hasError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			assert.Len(t, output, len(test.expected))

			assert.Equal(t, test.expected, output)
		})
	}
}

func TestCron_parseRange_BoundaryValues(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected map[int]struct{}
		min      int
		max      int
		hasError bool
	}{
		{
			name:  "Lower Boundary",
			input: "1-1",
			expected: map[int]struct{}{
				1: {},
			},
			min:      1,
			max:      10,
			hasError: false,
		},
		{
			name:  "Upper Boundary",
			input: "10-10",
			expected: map[int]struct{}{
				10: {},
			},
			min:      1,
			max:      10,
			hasError: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, err := parseRange(test.input, test.min, test.max)
			if test.hasError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, test.expected, output, "Expected: %v, got: %v", test.expected, output)
		})
	}
}

func TestCron_parsePart_InputFormats(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected map[int]struct{}
		min      int
		max      int
		hasError bool
	}{
		{
			name:  "Valid Input with Multiple Values",
			input: "1,5,7",
			expected: map[int]struct{}{
				1: {}, 5: {}, 7: {},
			},
			min:      1,
			max:      10,
			hasError: false,
		},
		{
			name:     "Invalid Input Format",
			input:    "1,a,3",
			expected: nil,
			min:      1,
			max:      10,
			hasError: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, err := parsePart(test.input, test.min, test.max)
			if test.hasError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, test.expected, output)
		})
	}
}

func TestCron_parseRange_ErrorHandling(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		min      int
		max      int
		hasError bool
	}{
		{
			name:     "Empty String Input",
			input:    "",
			min:      1,
			max:      10,
			hasError: true,
		},
		{
			name:     "Out of Range Input",
			input:    "15-20",
			min:      1,
			max:      10,
			hasError: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseRange(test.input, test.min, test.max)
			if test.hasError {
				require.Error(t, err, "Expected an error for input: %s", test.input)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestCron_parseRange_SuccessCases(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected map[int]struct{}
		min      int
		max      int
	}{
		{
			name:  "Full Range",
			input: "1-10",
			expected: map[int]struct{}{
				1: {}, 2: {}, 3: {}, 4: {}, 5: {}, 6: {}, 7: {}, 8: {}, 9: {}, 10: {},
			},
			min: 1, max: 10,
		},
		{
			name:  "Partial Range",
			input: "5-7",
			expected: map[int]struct{}{
				5: {}, 6: {}, 7: {},
			},
			min: 1, max: 10,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, err := parseRange(test.input, test.min, test.max)
			require.NoError(t, err)

			assert.Equal(t, test.expected, output)
		})
	}
}

func TestCron_parsePart(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected map[int]struct{}
		min      int
		max      int
		hasError bool
	}{
		{
			name:  "Single Value",
			input: "5",
			expected: map[int]struct{}{
				5: {},
			},
			min:      1,
			max:      10,
			hasError: false,
		},
		{
			name:  "Valid Multiple Values",
			input: "1,3,5",
			expected: map[int]struct{}{
				1: {}, 3: {}, 5: {},
			},
			min:      1,
			max:      10,
			hasError: false,
		},
		{
			name:     "Invalid Value",
			input:    "15",
			expected: nil,
			min:      1,
			max:      10,
			hasError: true,
		},
		{
			name:     "Invalid Format",
			input:    "1,2,a",
			expected: nil,
			min:      1,
			max:      10,
			hasError: true,
		},
	}

	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, err := parsePart(test.input, test.min, test.max)
			if test.hasError {
				require.Error(t, err, "TEST[%d] - Expected error but got none", i)
			} else {
				require.NoError(t, err, "TEST[%d] - Expected no error but got: %v", i, err)
			}

			assert.Len(t, output, len(test.expected), "TEST[%d] - Expected length: %v, got: %v", i, len(test.expected), len(output))

			assert.Equal(t, test.expected, output, "TEST[%d] - Expected: %v, got: %v", i, test.expected, output)
		})
	}
}

func TestCronTab_runScheduled_Panic(t *testing.T) {
	testCases := []struct {
		desc               string
		setupContainer     func(t *testing.T) *container.Container
		jobName            string
		panicMessage       string
		expectMetricsCalls bool
	}{
		{
			desc: "panic with metrics",
			setupContainer: func(t *testing.T) *container.Container {
				t.Helper()

				mockContainer, mocks := container.NewMockContainer(t)

				// Expect metrics registration
				mocks.Metrics.EXPECT().NewHistogram("app_cron_job_duration", gomock.Any(), gomock.Any()).Times(1)
				mocks.Metrics.EXPECT().NewCounter("app_cron_job_total", gomock.Any()).Times(1)
				mocks.Metrics.EXPECT().NewCounter("app_cron_job_success", gomock.Any()).Times(1)
				mocks.Metrics.EXPECT().NewCounter("app_cron_job_failures", gomock.Any()).Times(1)

				// Expect metrics recording during panic
				mocks.Metrics.EXPECT().IncrementCounter(gomock.Any(), "app_cron_job_total", "job", "panic-job").Times(1)
				mocks.Metrics.EXPECT().RecordHistogram(gomock.Any(), "app_cron_job_duration", gomock.Any(), "job", "panic-job").Times(1)
				mocks.Metrics.EXPECT().IncrementCounter(gomock.Any(), "app_cron_job_failures", "job", "panic-job").Times(1)

				return mockContainer
			},
			jobName:            "panic-job",
			panicMessage:       "simulated panic with metrics",
			expectMetricsCalls: true,
		},
		{
			desc: "panic without metrics",
			setupContainer: func(*testing.T) *container.Container {
				return &container.Container{
					Logger: logging.NewMockLogger(logging.INFO),
				}
			},
			jobName:            "panic-job-no-metrics",
			panicMessage:       "simulated panic without metrics",
			expectMetricsCalls: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			logs := testutil.StderrOutputForFunc(func() {
				cntnr := tc.setupContainer(t)

				j := &job{
					sec:       map[int]struct{}{1: {}},
					min:       map[int]struct{}{1: {}},
					hour:      map[int]struct{}{1: {}},
					day:       map[int]struct{}{1: {}},
					month:     map[int]struct{}{1: {}},
					dayOfWeek: map[int]struct{}{1: {}},
					name:      tc.jobName,
					fn: func(*Context) {
						panic(tc.panicMessage)
					},
				}

				var c *Crontab
				if tc.expectMetricsCalls {
					c = NewCron(cntnr)
					defer c.Stop()

					c.jobs = []*job{j}
				} else {
					c = newTestCrontab(cntnr, j)
				}

				c.runScheduled(time.Date(2024, 1, 1, 1, 1, 1, 1, time.Local))
				time.Sleep(200 * time.Millisecond)
			})

			assert.Contains(t, logs, fmt.Sprintf("Panic in cron job %s", tc.jobName))
			assert.Contains(t, logs, tc.panicMessage)
		})
	}
}

func TestCronTab_runScheduled_NilLoggerAndContainer(t *testing.T) {
	tests := []struct {
		desc  string
		cntnr *container.Container
	}{
		{"nil container", nil},
		{"container without logger", &container.Container{}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ran := make(chan struct{}, 1)

			c := newTestCrontab(tc.cntnr, everySecondJob("nil-logger-job", func(*Context) { ran <- struct{}{} }))

			// A panic here happens on the job's own goroutine and kills the test
			// binary, so reaching Stop at all is the assertion.
			c.runScheduled(time.Date(2024, 1, 1, 1, 1, 1, 1, time.Local))
			c.Stop()

			assert.Empty(t, ran, "job must be skipped when it cannot log")
		})
	}
}

func TestCrontab_Stop_JoinsInFlightJobs(t *testing.T) {
	release := make(chan struct{})

	var runs atomic.Int64

	c := newTestCrontab(&container.Container{Logger: logging.NewMockLogger(logging.ERROR)},
		everySecondJob("slow-job", func(*Context) {
			runs.Add(1)
			<-release
		}))

	c.runScheduled(time.Date(2024, 1, 1, 1, 1, 1, 1, time.Local))

	stopped := make(chan struct{})

	go func() {
		c.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
		t.Fatal("Stop returned while a job was still running")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)

	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop did not return after the job finished")
	}

	require.Equal(t, int64(1), runs.Load(), "Stop must return only after the dispatched job has run")

	// A tick that lands after Stop must not dispatch anything more. The second Stop joins
	// whatever that tick dispatched, so the count below is read after any such job has finished.
	c.runScheduled(time.Date(2024, 1, 1, 1, 1, 1, 1, time.Local))
	c.Stop()

	require.Equal(t, int64(1), runs.Load(), "a tick after Stop must not dispatch a job")
}

func TestCrontab_Stop(t *testing.T) {
	mockContainer, mocks := container.NewMockContainer(t)

	mocks.Metrics.EXPECT().NewHistogram("app_cron_job_duration", gomock.Any(), gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_total", gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_success", gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewCounter("app_cron_job_failures", gomock.Any()).AnyTimes()

	c := NewCron(mockContainer)

	c.Stop()

	require.ErrorIs(t, c.ctx.Err(), context.Canceled, "Stop must cancel the scheduler context")
}

// newTestCrontab builds a Crontab by hand, without the ticker goroutine NewCron starts.
func newTestCrontab(cntnr *container.Container, jobs ...*job) *Crontab {
	ctx, cancel := context.WithCancel(context.Background())

	return &Crontab{
		ticker:    time.NewTicker(time.Second),
		container: cntnr,
		jobs:      jobs,
		ctx:       ctx,
		cancel:    cancel,
	}
}

// halt cancels the scheduler context that every run derives from.
func TestCrontab_halt_CancelsContext(t *testing.T) {
	c := NewCron(&container.Container{Logger: logging.NewMockLogger(logging.ERROR)})

	require.NoError(t, c.ctx.Err(), "the context must be live until halt")

	c.halt()

	require.ErrorIs(t, c.ctx.Err(), context.Canceled)
}

// A run derives from the parent it is given, so a canceled parent reaches the job as canceled.
func TestJob_run_ParentCanceled(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()

	var got error

	logs := testutil.StdoutOutputForFunc(func() {
		everySecondJob("parent-canceled", func(ctx *Context) { got = ctx.Err() }).
			run(parent, &container.Container{Logger: logging.NewLogger(logging.INFO)})
	})

	require.ErrorIs(t, got, context.Canceled)
	assert.Contains(t, logs, "Finished cron job: parent-canceled")
}

func BenchmarkJobRun(b *testing.B) {
	cntnr := &container.Container{Logger: logging.NewMockLogger(logging.ERROR)}
	j := everySecondJob("bench", func(*Context) {})
	ctx := context.Background()

	b.ReportAllocs()

	for b.Loop() {
		j.run(ctx, cntnr)
	}
}

// everySecondJob returns a job that fires on the tick used by runScheduled in these tests.
func everySecondJob(name string, fn CronFunc) *job {
	return &job{
		sec:       map[int]struct{}{1: {}},
		min:       map[int]struct{}{1: {}},
		hour:      map[int]struct{}{1: {}},
		day:       map[int]struct{}{1: {}},
		month:     map[int]struct{}{1: {}},
		dayOfWeek: map[int]struct{}{1: {}},
		name:      name,
		fn:        fn,
	}
}

// Issue #4632: a job's context must be canceled when the scheduler stops, so a job that
// waits on ctx.Done() ends on Stop instead of holding the join open.
func TestCrontab_Stop_CancelsInFlightJobContext(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	jobErr := make(chan error, 1)

	// If cancellation is missing the job never sees ctx.Done(); releasing it here keeps a
	// failing run from leaking a blocked goroutine (and Stop) past the test.
	t.Cleanup(func() { close(release) })

	c := newTestCrontab(&container.Container{Logger: logging.NewMockLogger(logging.ERROR)},
		everySecondJob("ctx-aware-job", func(ctx *Context) {
			close(started)

			select {
			case <-ctx.Done():
			case <-release:
			}

			jobErr <- ctx.Err()
		}))

	c.runScheduled(time.Date(2024, 1, 1, 1, 1, 1, 1, time.Local))
	<-started

	stopped := make(chan struct{})

	go func() {
		c.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop did not return: the running job's context was not canceled")
	}

	require.ErrorIs(t, <-jobErr, context.Canceled, "the job must observe its context as canceled")
}

// Issue #4632: the job's logger is built from the job's span context, so every log line of a
// run carries the same trace ID as ctx.GetCorrelationID().
func TestCron_JobLoggerCarriesTraceID(t *testing.T) {
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	var correlationID string

	out := testutil.StdoutOutputForFunc(func() {
		c := newTestCrontab(&container.Container{Logger: logging.NewLogger(logging.INFO)},
			everySecondJob("traced-job", func(ctx *Context) {
				correlationID = ctx.GetCorrelationID()
				ctx.Info("inside traced-job")
			}))

		c.runScheduled(time.Date(2024, 1, 1, 1, 1, 1, 1, time.Local))
		c.Stop()
	})

	require.NotEmpty(t, correlationID)
	require.NotEqual(t, "00000000000000000000000000000000", correlationID, "the job span must be a real, sampled span")

	var seen int

	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		var entry map[string]any

		require.NoError(t, json.Unmarshal([]byte(line), &entry), "log line is not JSON: %q", line)

		msg := fmt.Sprint(entry["message"])
		if !strings.Contains(msg, "traced-job") {
			continue
		}

		seen++

		assert.Equal(t, correlationID, entry["trace_id"], "log line %q must carry the job's trace ID", msg)
	}

	// Starting, the job's own line, and Finished.
	assert.Equal(t, 3, seen, "expected three log lines for the job, got output:\n%s", out)
}

func TestErrParsing_Error(t *testing.T) {
	tests := []struct {
		name     string
		err      errParsing
		expected string
	}{
		{
			name:     "With base",
			err:      errParsing{invalidPart: "abc", base: "abc/5"},
			expected: "unable to parse abc part in abc/5",
		},
		{
			name:     "Without base",
			err:      errParsing{invalidPart: "xyz"},
			expected: "unable to parse xyz",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.err.Error())
		})
	}
}

func TestErrOutOfRange_Error(t *testing.T) {
	err := errOutOfRange{rangeVal: "65", input: "65-70", min: 0, max: 59}

	expected := "out of range for 65 in 65-70. 65 must be in range 0-59"
	assert.Equal(t, expected, err.Error())
}

func TestErrReversedRange_Error(t *testing.T) {
	err := errReversedRange{start: 10, end: 5, input: "10-5/2"}

	expected := "range start 10 is greater than end 5 in 10-5/2"
	assert.Equal(t, expected, err.Error())
}

func TestErrInvalidStep_Error(t *testing.T) {
	err := errInvalidStep{input: "*/0"}

	expected := "step must be greater than 0 in */0"
	assert.Equal(t, expected, err.Error())
}

func TestErrEmptyListValue_Error(t *testing.T) {
	err := errEmptyListValue{input: "*/30,"}

	expected := "empty value in list in */30,"
	assert.Equal(t, expected, err.Error())
}

func TestJob_tick_SecNilAndNonZeroSec(t *testing.T) {
	// When sec is nil, tick should only match when t.sec == 0
	j := &job{
		min:       map[int]struct{}{30: {}},
		hour:      map[int]struct{}{12: {}},
		day:       map[int]struct{}{15: {}},
		month:     map[int]struct{}{6: {}},
		dayOfWeek: map[int]struct{}{},
	}

	tests := []struct {
		name     string
		tick     *tick
		expected bool
	}{
		{
			name:     "sec is nil and tick sec is 0 matches",
			tick:     &tick{sec: 0, min: 30, hour: 12, day: 15, month: 6, dayOfWeek: 3},
			expected: true,
		},
		{
			name:     "sec is nil and tick sec is non-zero does not match",
			tick:     &tick{sec: 15, min: 30, hour: 12, day: 15, month: 6, dayOfWeek: 3},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, j.tick(tt.tick))
		})
	}
}

func TestNoopRequest(t *testing.T) {
	n := noopRequest{}

	assert.Equal(t, "gofr", n.HostName())
	assert.Empty(t, n.Param("key"))
	assert.Empty(t, n.PathParam("key"))
	assert.Nil(t, n.Params("key"))
	require.NoError(t, n.Bind(nil))
	assert.NotNil(t, n.Context())
}
