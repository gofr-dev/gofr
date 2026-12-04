package gofr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/ai"
	"gofr.dev/pkg/gofr/testutil"
)

type collectingObserver struct{ events []ai.UsageEvent }

func (c *collectingObserver) ObserveUsage(_ context.Context, e *ai.UsageEvent) {
	c.events = append(c.events, *e)
}

// The model GoFr wires from LLM_PROVIDER inside New() is reached by an observer the app registers
// afterwards: the observer is read at call time, not captured when the model is added.
func TestApp_UseLLMUsageObserver_ReachesEnvWiredModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-test","choices":[{"message":{"role":"assistant","content":"hi"}}],` +
			`"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`))
	}))
	t.Cleanup(srv.Close)

	testutil.NewServerConfigs(t)
	t.Setenv("LLM_PROVIDER", "openai")
	t.Setenv("LLM_MODEL", "gpt-test")
	t.Setenv("LLM_BASE_URL", srv.URL)
	t.Setenv("OPENAI_API_KEY", "test-key")

	app := New()

	obs := &collectingObserver{}
	app.UseLLMUsageObserver(obs)

	ctx := ai.WithLabels(t.Context(), "tenant", "acme")
	_, err := app.container.LLM().Generate(ctx, "hello")
	require.NoError(t, err)

	require.Len(t, obs.events, 1)
	e := obs.events[0]
	assert.Equal(t, "openai", e.Provider)
	assert.Equal(t, "gpt-test", e.Model)
	assert.Equal(t, "generate", e.Op)
	assert.Equal(t, 5, e.Usage.PromptTokens)
	assert.Equal(t, 2, e.Usage.CompletionTokens)
	assert.Equal(t, "acme", e.Labels["tenant"])
	assert.NotEmpty(t, e.CallID)
}

// One observer covers every model, whether it was added before or after the observer was set.
func TestApp_UseLLMUsageObserver_CoversEveryModel(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()
	app.AddLLM(&testLLM{})

	obs := &collectingObserver{}
	app.UseLLMUsageObserver(obs)

	app.AddLLM(&testLLM{}, WithName("fast"))

	_, err := app.container.LLM().Chat(t.Context(), nil)
	require.NoError(t, err)

	_, err = app.container.LLM("fast").Chat(t.Context(), nil)
	require.NoError(t, err)

	assert.Len(t, obs.events, 2)
}

// Without an observer, calls behave as before.
func TestApp_UseLLMUsageObserver_NoneSet(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()
	app.AddLLM(&testLLM{})

	_, err := app.container.LLM().Chat(t.Context(), nil)
	require.NoError(t, err)
}

// Setting nil removes a previously registered observer.
func TestApp_UseLLMUsageObserver_NilClears(t *testing.T) {
	testutil.NewServerConfigs(t)

	app := New()
	app.AddLLM(&testLLM{})

	obs := &collectingObserver{}
	app.UseLLMUsageObserver(obs)
	app.UseLLMUsageObserver(nil)

	_, err := app.container.LLM().Chat(t.Context(), nil)
	require.NoError(t, err)
	assert.Empty(t, obs.events)
}
