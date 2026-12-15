package redis

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/alicebob/miniredis/v2"
	otel "github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/mock/gomock"
)

// newHookedClientWithAuth is newHookedClient against a server that requires
// password (and username, when not empty), so go-redis sends its own
// HELLO ... AUTH handshake through the hook.
func newHookedClientWithAuth(t *testing.T, hideArgs bool, username, password string) (*redis.Client, *queryLogRecorder) {
	t.Helper()

	s, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(s.Close)

	if username != "" {
		s.RequireUserAuth(username, password)
	} else {
		s.RequireAuth(password)
	}

	mockMetrics := NewMockMetrics(gomock.NewController(t))
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), "app_redis_stats", gomock.Any(),
		"hostname", gomock.Any(), "type", gomock.Any()).AnyTimes()

	recorder := &queryLogRecorder{}
	rc := redis.NewClient(&redis.Options{Addr: s.Addr(), Username: username, Password: password})
	rc.AddHook(&redisHook{config: &Config{hideArgs: hideArgs}, logger: recorder, metrics: mockMetrics})

	t.Cleanup(func() { _ = rc.Close() })

	return rc, recorder
}

// renderedLog returns every text form of a log entry: String, PrettyPrint and JSON.
func renderedLog(t *testing.T, ql *QueryLog) string {
	t.Helper()

	var pretty bytes.Buffer

	ql.PrettyPrint(&pretty)

	js, err := json.Marshal(ql)
	require.NoError(t, err)

	return ql.String() + "\n" + pretty.String() + "\n" + string(js)
}

// Old code: ProcessHook (hook.go:92-97) logs cmd.Args() verbatim when hideArgs is
// false, so the HELLO that go-redis sends on a new connection carries the password.
// The hidden rows are controls and already pass.
func TestRedisHook_HandshakePasswordNotLogged(t *testing.T) {
	testCases := []struct {
		desc     string
		username string
		wantUser string
		hideArgs bool
	}{
		{desc: "password only", wantUser: "default"},
		{desc: "username and password", username: "app", wantUser: "app"},
		{desc: "password only, hidden", wantUser: "default", hideArgs: true},
		{desc: "username and password, hidden", username: "app", wantUser: "app", hideArgs: true},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			rc, recorder := newHookedClientWithAuth(t, tc.hideArgs, tc.username, "s3cret")

			require.NoError(t, rc.Ping(t.Context()).Err())

			out := renderedLog(t, recorder.lastLog(t, "hello"))

			assert.NotContains(t, out, "s3cret")

			if !tc.hideArgs {
				assert.Contains(t, out, "auth")
				assert.Contains(t, out, tc.wantUser)
				assert.Contains(t, out, redactedArg)
			}
		})
	}
}

// Old code: same verbatim logging at hook.go:92-97 for every credential command.
func TestRedisHook_CredentialCommandsNotLogged(t *testing.T) {
	testCases := []struct {
		desc string
		args []any
	}{
		{desc: "auth", args: []any{"auth", "s3cret"}},
		{desc: "auth with username", args: []any{"auth", "app", "s3cret"}},
		{desc: "config set requirepass", args: []any{"config", "set", "requirepass", "s3cret"}},
		{desc: "acl setuser", args: []any{"acl", "setuser", "app", "on", ">s3cret"}},
		{desc: "migrate auth", args: []any{"migrate", "h", "6379", "", 0, 1000, "auth", "s3cret", "keys", "k"}},
		{desc: "migrate auth2", args: []any{"migrate", "h", "6379", "", 0, 1000, "auth2", "app", "s3cret", "keys", "k"}},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			rc, recorder := newHookedClient(t, false)

			// miniredis may reject the command; the hook logs after next either way.
			_ = rc.Do(t.Context(), tc.args...).Err()

			out := renderedLog(t, recorder.lastLog(t, tc.args[0].(string)))

			assert.NotContains(t, out, "s3cret")
			assert.Contains(t, out, redactedArg)
			assert.Contains(t, out, tc.args[0])
		})
	}
}

// Old code: pipelineCmds.texts (hook.go:142) logs cmd.String(), which prints every
// argument of an AUTH queued on a pipeline.
func TestRedisHook_PipelineCredentialNotLogged(t *testing.T) {
	rc, recorder := newHookedClient(t, false)

	_, _ = rc.Pipelined(t.Context(), func(pipe redis.Pipeliner) error {
		pipe.Do(t.Context(), "auth", "s3cret")
		pipe.Get(t.Context(), "key")

		return nil
	})

	logged := recorder.lastLog(t, queryPipeline)

	assert.NotContains(t, renderedLog(t, logged), "s3cret")

	texts := logged.Args.([]any)[0].(pipelineCmds).texts()

	require.Len(t, texts, 2)
	assert.Contains(t, texts[0], "auth "+redactedArg)
	assert.Contains(t, texts[1], "get key")
}

// Old code: credentialArgs does not exist, so this does not compile.
func Test_credentialArgs(t *testing.T) {
	testCases := []struct {
		desc string
		args []any
		want []bool
	}{
		{desc: "plain set", args: []any{"set", "k", "v"}},
		{desc: "upper case AUTH", args: []any{"AUTH", "p"}, want: []bool{false, true}},
		{desc: "auth with username", args: []any{"auth", "u", "p"}, want: []bool{false, false, true}},
		{desc: "hello auth", args: []any{"hello", 3, "auth", "u", "p"}, want: []bool{false, false, false, false, true}},
		{
			desc: "hello setname named auth before AUTH",
			args: []any{"hello", 3, "setname", "auth", "auth", "u", "p"},
			want: []bool{false, false, false, false, false, false, true},
		},
		{
			desc: "migrate password that is the word auth",
			args: []any{"migrate", "h", "1", "", 0, 10, "auth", "auth", "keys", "k"},
			want: []bool{false, false, false, false, false, false, false, true, false, false},
		},
		{desc: "byte slice arg", args: []any{[]byte("AUTH"), []byte("p")}, want: []bool{false, true}},
		{desc: "short acl rule", args: []any{"acl", "setuser", "u", ">"}},
		{desc: "acl rule", args: []any{"acl", "setuser", "u", "on", ">p"}, want: []bool{false, false, false, false, true}},
		{desc: "config set requirepass", args: []any{"config", "set", "requirepass", "p"}, want: []bool{false, false, false, true}},
		{desc: "config set other", args: []any{"config", "set", "maxmemory", "1"}},
		{desc: "config get requirepass", args: []any{"config", "get", "requirepass"}},
		{
			desc: "sentinel config set sentinel-pass",
			args: []any{"sentinel", "config", "set", "sentinel-pass", "p"},
			want: []bool{false, false, false, false, true},
		},
		{
			desc: "sentinel set auth-pass",
			args: []any{"sentinel", "set", "m", "auth-pass", "p"},
			want: []bool{false, false, false, false, true},
		},
		{
			desc: "sentinel rename-command skips its two values",
			args: []any{"sentinel", "set", "m", "rename-command", "auth-pass", "x", "auth-pass", "p"},
			want: []bool{false, false, false, false, false, false, false, true},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, credentialArgs(tc.args))
		})
	}
}

// credentialArgs runs for every logged command, so a command without credentials must not
// allocate, whatever the case or type of its name.
func Test_credentialArgs_NoAllocationWithoutCredentials(t *testing.T) {
	testCases := []struct {
		desc string
		args []any
	}{
		{desc: "lower case name", args: []any{"get", "k"}},
		{desc: "upper case name", args: []any{"GET", "k"}},
		{desc: "byte slice name", args: []any{[]byte("GET"), "k"}},
		{desc: "name longer than any credential command", args: []any{"ZRANGEBYSCORE", "k", "0", "1"}},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Zero(t, testing.AllocsPerRun(100, func() { _ = credentialArgs(tc.args) }))
		})
	}
}

// Regression guard, green on old code: redisotel's DefaultCommandFilter drops
// the AUTH and credentialed HELLO spans of the handshake, so no span carries
// the password; this pins that through future go-redis bumps.
func TestTracing_HandshakePasswordNotInSpan(t *testing.T) {
	s, err := miniredis.Run()
	require.NoError(t, err)

	defer s.Close()

	s.RequireAuth("s3cret")

	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	rc := redis.NewClient(&redis.Options{Addr: s.Addr(), Password: "s3cret"})
	defer rc.Close()

	opts := append(tracingOptions(&Config{}), otel.WithTracerProvider(tp))
	require.NoError(t, otel.InstrumentTracing(rc, opts...))

	require.NoError(t, rc.Ping(t.Context()).Err())

	var sawPing bool

	for _, span := range exporter.GetSpans() {
		sawPing = sawPing || span.Name == "ping"

		for _, attr := range span.Attributes {
			assert.NotContains(t, attr.Value.String(), "s3cret", "span %q attribute %q", span.Name, attr.Key)
		}
	}

	require.True(t, sawPing, "positive control: the ping span must have been exported")
}
