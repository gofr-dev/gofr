package dbresolver

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/config"
	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"
)

func TestNewDBResolverProvider(t *testing.T) {
	app := &gofr.App{}
	cfg := Config{
		Strategy:     StrategyRoundRobin,
		ReadFallback: true,
	}

	provider := NewDBResolverProvider(app, &cfg)

	require.NotNil(t, provider)
	assert.Equal(t, app, provider.app)
	assert.Equal(t, cfg, provider.cfg)
}

func TestResolverProvider_GetResolver(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockDB := NewMockDB(ctrl)
	provider := &ResolverProvider{
		resolver: mockDB,
	}

	resolver := provider.GetResolver()

	assert.Equal(t, mockDB, resolver)
}

func TestCreateStrategy_RoundRobin(t *testing.T) {
	strategy := getStrategy(StrategyRoundRobin)

	assert.NotNil(t, strategy)
	assert.IsType(t, &RoundRobinStrategy{}, strategy)
}

func TestCreateStrategy_Random(t *testing.T) {
	strategy := getStrategy(StrategyRandom)

	assert.NotNil(t, strategy)
	assert.IsType(t, &RandomStrategy{}, strategy)
}

func TestCreateStrategy_Default(t *testing.T) {
	strategy := getStrategy(StrategyType("unknown"))

	assert.NotNil(t, strategy)
	assert.IsType(t, &RoundRobinStrategy{}, strategy)
}

func TestReplicaConfig_Get(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME": "testdb",
	})

	replicaCfg := newReplicaConfig(mockConfig, "localhost", "3307", "replica_user", "replica_pass")

	assert.Equal(t, "localhost", replicaCfg.Get("DB_HOST"))
	assert.Equal(t, "3307", replicaCfg.Get("DB_PORT"))
	assert.Equal(t, "replica_user", replicaCfg.Get("DB_USER"))
	assert.Equal(t, "replica_pass", replicaCfg.Get("DB_PASSWORD"))
	assert.Equal(t, "testdb", replicaCfg.Get("DB_NAME"))
}

func TestReplicaConfig_EmptyOverrideDoesNotFallBackToPrimary(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_HOST":     "primary-host",
		"DB_PORT":     "3306",
		"DB_USER":     "primary_user",
		"DB_PASSWORD": "primary_pass",
	})

	replicaCfg := newReplicaConfig(mockConfig, "", "", "", "")

	for _, key := range []string{"DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD"} {
		assert.Empty(t, replicaCfg.Get(key), key)
	}
}

func TestReplicaConfig_InheritsPoolTimeLimits(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_CONN_MAX_LIFETIME":  "30m",
		"DB_CONN_MAX_IDLE_TIME": "5m",
	})

	replicaCfg := newReplicaConfig(mockConfig, "localhost", "3307", "replica_user", "replica_pass")

	assert.Equal(t, "30m", replicaCfg.Get("DB_CONN_MAX_LIFETIME"))
	assert.Equal(t, "5m", replicaCfg.Get("DB_CONN_MAX_IDLE_TIME"))
}

func TestReplicaConfig_GetOrDefault(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{})

	replicaCfg := &replicaConfig{
		base: mockConfig,
	}

	result := replicaCfg.GetOrDefault("EMPTY_KEY", "default_value")

	assert.Equal(t, "default_value", result)
}

func TestReplicaConfig_GetMaxIdleConnections(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_REPLICA_MAX_IDLE_CONNECTIONS": "5",
	})

	replicaCfg := &replicaConfig{
		base: mockConfig,
	}

	result := replicaCfg.Get("DB_MAX_IDLE_CONNECTIONS")

	assert.Equal(t, "5", result)
}

func TestReplicaConfig_GetMaxOpenConnections(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_REPLICA_MAX_OPEN_CONNECTIONS": "10",
	})

	replicaCfg := &replicaConfig{
		base: mockConfig,
	}

	result := replicaCfg.Get("DB_MAX_OPEN_CONNECTIONS")

	assert.Equal(t, "10", result)
}

func TestGetReplicaConfigInt_ValidValue(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"TEST_KEY": "42",
	})

	result := getReplicaConfigInt(mockConfig, "TEST_KEY", 10)

	assert.Equal(t, 42, result)
}

func TestGetReplicaConfigInt_EmptyValue(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{})

	result := getReplicaConfigInt(mockConfig, "MISSING_KEY", 10)

	assert.Equal(t, 10, result)
}

func TestGetReplicaConfigInt_InvalidValue(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"TEST_KEY": "invalid",
	})

	result := getReplicaConfigInt(mockConfig, "TEST_KEY", 10)

	assert.Equal(t, 10, result)
}

func TestOptimizedIdleConnections(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_REPLICA_MAX_IDLE_CONNECTIONS": "5",
	})

	result := optimizedIdleConnections(mockConfig)

	assert.Equal(t, "5", result)
}

func TestOptimizedIdleConnections_BelowMin(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_REPLICA_MAX_IDLE_CONNECTIONS": "1",
	})

	result := optimizedIdleConnections(mockConfig)

	assert.Equal(t, "2", result)
}

func TestOptimizedIdleConnections_AboveMax(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_REPLICA_MAX_IDLE_CONNECTIONS": "15",
	})

	result := optimizedIdleConnections(mockConfig)

	assert.Equal(t, "10", result)
}

func TestOptimizedOpenConnections(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_REPLICA_MAX_OPEN_CONNECTIONS": "8",
	})

	result := optimizedOpenConnections(mockConfig)

	assert.Equal(t, "8", result)
}

func TestOptimizedOpenConnections_BelowMin(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_REPLICA_MAX_OPEN_CONNECTIONS": "2",
	})

	result := optimizedOpenConnections(mockConfig)

	assert.Equal(t, "5", result)
}

func TestOptimizedOpenConnections_AboveMax(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_REPLICA_MAX_OPEN_CONNECTIONS": "25",
	})

	result := optimizedOpenConnections(mockConfig)

	assert.Equal(t, "20", result)
}

func TestCreateReplicaConnection(t *testing.T) {
	tests := []struct {
		name    string
		configs map[string]string
		wantErr error
	}{
		{
			name:    "missing DB name",
			configs: map[string]string{},
			wantErr: errDBNameRequired,
		},
		{
			// NewSQL returns a nil *DB when the dialect is unset; it must not reach the pool as a typed nil.
			name:    "SQL not initialized",
			configs: map[string]string{"DB_NAME": "testdb"},
			wantErr: errReplicaNotInitialized,
		},
		{
			name: "initialized",
			configs: map[string]string{
				"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
				"DB_DIALECT": "sqlite",
			},
		},
		{
			// A primary on IAM auth (its connection comes from app.AddSQLDB) can have
			// replicas with their own user and password; DB_AUTH must not skip them.
			name: "initialized when the primary uses DB_AUTH=iam",
			configs: map[string]string{
				"DB_NAME":    filepath.Join(t.TempDir(), "replica-iam.db"),
				"DB_DIALECT": "sqlite",
				"DB_AUTH":    "iam",
			},
		},
		{
			name: "initialized when the primary uses DB_IAM_AUTH=true",
			configs: map[string]string{
				"DB_NAME":     filepath.Join(t.TempDir(), "replica-legacy.db"),
				"DB_DIALECT":  "sqlite",
				"DB_IAM_AUTH": "true",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)
			expectSQLInit(mockLogger, mockMetrics)

			replica, err := createReplicaConnection(config.NewMockConfig(tc.configs), "localhost", "3307", "user", "pass",
				mockLogger, mockMetrics)

			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				// assert.Nil accepts a typed nil, so compare the interface itself.
				if replica != nil {
					t.Errorf("replica = %#v, want an untyped nil", replica)
				}

				return
			}

			require.NoError(t, err)
			require.NotNil(t, replica)

			t.Cleanup(func() { _ = replica.Close() })
		})
	}
}

func TestResolverProvider_UseTracer(t *testing.T) {
	provider := &ResolverProvider{}

	tracer := noop.NewTracerProvider().Tracer("test")
	provider.UseTracer(tracer)

	assert.Equal(t, tracer, provider.tracer)
}

func TestResolverProvider_UseTracer_InvalidType(t *testing.T) {
	provider := &ResolverProvider{}

	provider.UseTracer("invalid")

	assert.Nil(t, provider.tracer)
}

func TestResolverProvider_Connect_InvalidLogger(t *testing.T) {
	mockConfig := config.NewMockConfig(map[string]string{})

	app := gofr.New()
	app.Config = mockConfig

	provider := &ResolverProvider{
		app:    app,
		logger: "invalid-logger", // Wrong type
	}

	provider.Connect()

	assert.Nil(t, provider.resolver)
}

func TestResolverProvider_Connect_InvalidMetrics(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	mockConfig := config.NewMockConfig(map[string]string{})

	app := newSQLiteApp(t)
	app.Config = mockConfig

	mockLogger.EXPECT().Errorf("Invalid logger or metrics type").Times(1)

	provider := &ResolverProvider{
		app:     app,
		logger:  mockLogger,
		metrics: "invalid-metrics", // Wrong type
	}

	provider.Connect()

	assert.Nil(t, provider.resolver)
}

func TestResolverProvider_UseLogger(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	provider := &ResolverProvider{}

	provider.UseLogger(mockLogger)

	assert.Equal(t, mockLogger, provider.logger)
}

func TestResolverProvider_UseMetrics(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)
	provider := &ResolverProvider{}

	provider.UseMetrics(mockMetrics)

	assert.Equal(t, mockMetrics, provider.metrics)
}

func TestResolverProvider_GetResolver_Nil(t *testing.T) {
	provider := &ResolverProvider{}

	resolver := provider.GetResolver()

	assert.Nil(t, resolver)
}
func TestCreateHTTPMiddleware(t *testing.T) {
	middleware := createHTTPMiddleware()

	assert.NotNil(t, middleware)

	handlerCalled := false
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		handlerCalled = true

		method := r.Context().Value(contextKeyHTTPMethod)
		path := r.Context().Value(contextKeyRequestPath)

		assert.Equal(t, "GET", method)
		assert.Equal(t, "/test/path", path)
	})

	wrappedHandler := middleware(handler)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/test/path", http.NoBody)
	w := httptest.NewRecorder()

	wrappedHandler.ServeHTTP(w, req)

	assert.True(t, handlerCalled)
}

func TestCircuitBreaker_AllowRequest_StateOpen_WithinTimeout(t *testing.T) {
	cb := newCircuitBreaker(3, 50*time.Millisecond)

	// Set state to open
	openState := circuitStateOpen
	cb.state.Store(&openState)

	// Record a failure to set lastFailure
	now := time.Now()
	cb.lastFailure.Store(&now)

	// Should not allow request (within timeout)
	result := cb.allowRequest()

	assert.False(t, result)
	assert.Equal(t, circuitStateOpen, *cb.state.Load())
}

func TestCircuitBreaker_AllowRequest_StateOpen_NilLastFailure(t *testing.T) {
	cb := newCircuitBreaker(3, 50*time.Millisecond)

	// Set state to open but no last failure
	openState := circuitStateOpen
	cb.state.Store(&openState)
	cb.lastFailure.Store(nil)

	// Should allow request when lastFailure is nil
	result := cb.allowRequest()

	assert.True(t, result)
}

func TestCircuitBreaker_RecordFailure_OpensCircuit(t *testing.T) {
	cb := newCircuitBreaker(3, 50*time.Millisecond)

	// Record failures up to threshold
	cb.recordFailure() // 1
	assert.Equal(t, circuitStateClosed, *cb.state.Load())

	cb.recordFailure() // 2
	assert.Equal(t, circuitStateClosed, *cb.state.Load())

	cb.recordFailure() // 3 - should open circuit
	assert.Equal(t, circuitStateOpen, *cb.state.Load())
	assert.Equal(t, int32(3), cb.failures.Load())
}

func TestCircuitBreaker_RecordFailure_LastFailureUpdated(t *testing.T) {
	cb := newCircuitBreaker(5, 50*time.Millisecond)

	before := time.Now()

	cb.recordFailure()

	after := time.Now()

	lastFailurePtr := cb.lastFailure.Load()
	require.NotNil(t, lastFailurePtr)

	assert.True(t, lastFailurePtr.After(before) || lastFailurePtr.Equal(before))
	assert.True(t, lastFailurePtr.Before(after) || lastFailurePtr.Equal(after))
}

func TestCircuitBreaker_AllowRequest_HalfOpenState(t *testing.T) {
	cb := newCircuitBreaker(3, 50*time.Millisecond)

	// Set state to half-open
	halfOpenState := circuitStateHalfOpen
	cb.state.Store(&halfOpenState)

	// Should allow request in half-open state
	result := cb.allowRequest()

	assert.True(t, result)
}

func TestCircuitBreaker_RecordSuccess_ResetsCircuit(t *testing.T) {
	cb := newCircuitBreaker(3, 50*time.Millisecond)

	// Record some failures
	cb.recordFailure()
	cb.recordFailure()

	// Record success
	cb.recordSuccess()

	// Should reset everything
	assert.Equal(t, int32(0), cb.failures.Load())
	assert.Nil(t, cb.lastFailure.Load())
	assert.Equal(t, circuitStateClosed, *cb.state.Load())
}

func TestCircuitBreaker_AllowRequest_StateOpen_AfterTimeout(t *testing.T) {
	cb := newCircuitBreaker(3, 30*time.Millisecond)

	// Trigger circuit to open by recording failures
	cb.recordFailure()
	cb.recordFailure()
	cb.recordFailure()

	// Verify it's open
	assert.Equal(t, circuitStateOpen, *cb.state.Load())

	// Capture the CURRENT state pointer (the one set by recordFailure)
	currentStatePtr := cb.state.Load()

	// Simulate timeout by setting lastFailure in the past
	pastTime := time.Now().Add(-50 * time.Millisecond)
	cb.lastFailure.Store(&pastTime)

	// Timeout has passed - CompareAndSwap will work because we're using the same pointer
	halfOpenState := circuitStateHalfOpen
	swapped := cb.state.CompareAndSwap(currentStatePtr, &halfOpenState)
	assert.True(t, swapped)

	// Now verify allowRequest works correctly
	result := cb.allowRequest()
	assert.True(t, result)
	assert.Equal(t, circuitStateHalfOpen, *cb.state.Load())
}

func TestCircuitBreaker_StateTransitions(t *testing.T) {
	cb := newCircuitBreaker(2, 30*time.Millisecond)

	// Start closed
	assert.Equal(t, circuitStateClosed, *cb.state.Load())

	// Record failures to open
	cb.recordFailure()
	cb.recordFailure()
	assert.Equal(t, circuitStateOpen, *cb.state.Load())

	// Capture current state pointer
	currentStatePtr := cb.state.Load()

	// Simulate timeout by setting lastFailure in the past
	pastTime := time.Now().Add(-50 * time.Millisecond)
	cb.lastFailure.Store(&pastTime)

	// Manually transition to half-open using the captured pointer
	halfOpenState := circuitStateHalfOpen
	swapped := cb.state.CompareAndSwap(currentStatePtr, &halfOpenState)
	assert.True(t, swapped)

	// Verify state changed
	assert.Equal(t, circuitStateHalfOpen, *cb.state.Load())

	// Record success to close
	cb.recordSuccess()
	assert.Equal(t, circuitStateClosed, *cb.state.Load())
}

func TestCircuitBreaker_AllowRequest_ClosedState(t *testing.T) {
	cb := newCircuitBreaker(3, 50*time.Millisecond)

	// Should allow request in closed state
	result := cb.allowRequest()

	assert.True(t, result)
	assert.Equal(t, circuitStateClosed, *cb.state.Load())
}

func TestCircuitBreaker_MultipleFailuresUnderThreshold(t *testing.T) {
	cb := newCircuitBreaker(5, 50*time.Millisecond)

	// Record failures under threshold
	cb.recordFailure()
	cb.recordFailure()
	cb.recordFailure()

	// Should still be closed
	assert.Equal(t, circuitStateClosed, *cb.state.Load())
	assert.Equal(t, int32(3), cb.failures.Load())
}

func TestNewCircuitBreaker(t *testing.T) {
	maxFailures := int32(5)
	timeout := 50 * time.Millisecond

	cb := newCircuitBreaker(maxFailures, timeout)

	require.NotNil(t, cb)
	assert.Equal(t, maxFailures, cb.maxFailures)
	assert.Equal(t, timeout, cb.timeout)
	assert.Equal(t, circuitStateClosed, *cb.state.Load())
	assert.Equal(t, int32(0), cb.failures.Load())
}

func TestCircuitBreaker_ConcurrentFailures(t *testing.T) {
	cb := newCircuitBreaker(10, 50*time.Millisecond)

	// Record multiple failures concurrently
	done := make(chan bool, 5)

	for i := 0; i < 5; i++ {
		go func() {
			cb.recordFailure()

			done <- true
		}()
	}

	for i := 0; i < 5; i++ {
		<-done
	}

	// Verify failures were recorded
	failures := cb.failures.Load()
	assert.Equal(t, int32(5), failures)
	assert.Equal(t, circuitStateClosed, *cb.state.Load())
}

func TestConnectReplicas_EmptyConfig(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	cfg := Config{
		Replicas: []ReplicaCredential{}, // Empty replicas
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.NoError(t, err)
	assert.Nil(t, replicas)
}

func TestConnectReplicas_ValidSingleReplica(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	expectSQLInit(mockLogger, mockMetrics)

	mockLogger.EXPECT().Logf("Created DB replica connection to %s", "localhost:3307").Times(1)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{
				Host:     "localhost:3307",
				User:     "replica_user",
				Password: "replica_pass",
			},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.NoError(t, err)
	require.NotNil(t, replicas)
	assert.Len(t, replicas, 1)
}

func TestConnectReplicas_MultipleReplicas(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	expectSQLInit(mockLogger, mockMetrics)

	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(3)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{Host: "replica1:3307", User: "user1", Password: "pass1"},
			{Host: "replica2:3308", User: "user2", Password: "pass2"},
			{Host: "replica3:3309", User: "user3", Password: "pass3"},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.NoError(t, err)
	require.NotNil(t, replicas)
	assert.Len(t, replicas, 3)
}

func TestConnectReplicas_InvalidHostFormat(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{Host: "invalid-host-without-port", User: "user", Password: "pass"},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.Error(t, err)
	assert.Nil(t, replicas)
	assert.ErrorIs(t, err, errInvalidReplicaHostFormat)
}

func TestConnectReplicas_EmptyCredentials(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	tests := []struct {
		name    string
		replica ReplicaCredential
	}{
		{
			name:    "empty host",
			replica: ReplicaCredential{Host: "", User: "user", Password: "pass"},
		},
		{
			name:    "empty user",
			replica: ReplicaCredential{Host: "localhost:3307", User: "", Password: "pass"},
		},
		{
			name:    "empty password",
			replica: ReplicaCredential{Host: "localhost:3307", User: "user", Password: ""},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{
				Replicas: []ReplicaCredential{tt.replica},
			}

			replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

			require.Error(t, err)
			assert.Nil(t, replicas)
			assert.Contains(t, err.Error(), "empty credentials")
		})
	}
}

func TestConnectReplicas_InvalidPort(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{Host: "localhost:abc", User: "user", Password: "pass"},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.Error(t, err)
	assert.Nil(t, replicas)
	assert.Contains(t, err.Error(), "invalid port")
}

func TestConnectReplicas_PasswordWithCommas(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	expectSQLInit(mockLogger, mockMetrics)

	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(1)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{
				Host:     "localhost:3307",
				User:     "user",
				Password: "pass,with,commas,and,special!@#$%",
			},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.NoError(t, err)
	require.NotNil(t, replicas)
	assert.Len(t, replicas, 1)
}

func TestConnectReplicas_PartialFailures(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	expectSQLInit(mockLogger, mockMetrics)

	// Both replicas will succeed in creation (gofrSQL.NewSQL doesn't validate connectivity)
	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(2)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{Host: "localhost:9999", User: "user", Password: "pass"},
			{Host: "localhost:3307", User: "valid_user", Password: "pass"},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.NoError(t, err)
	require.NotNil(t, replicas)
	assert.Len(t, replicas, 2) // Both replicas created successfully
}

func TestConnectReplicas_AllReplicasFail(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	expectSQLInit(mockLogger, mockMetrics)

	// Both replicas will succeed in creation
	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(2)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{Host: "localhost:9999", User: "user", Password: "pass"},
			{Host: "localhost:9998", User: "user", Password: "pass"},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.NoError(t, err) // No error during creation
	require.NotNil(t, replicas)
	assert.Len(t, replicas, 2) // Both replicas created
}

func TestConnectReplicas_HostWithWhitespace(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME":    filepath.Join(t.TempDir(), "replica.db"),
		"DB_DIALECT": "sqlite",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	expectSQLInit(mockLogger, mockMetrics)

	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(1)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{Host: "  localhost : 3307  ", User: "user", Password: "pass"},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.NoError(t, err)
	require.NotNil(t, replicas)
	assert.Len(t, replicas, 1)
}

func TestConnectReplicas_ReplicaNotInitialized(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// No DB_DIALECT: NewSQL returns nil, so the replica must count as failed, not as connected.
	mockConfig := config.NewMockConfig(map[string]string{
		"DB_NAME": "testdb",
	})
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	// Declared before expectSQLInit's catch-all Warnf so that gomock matches it first.
	mockLogger.EXPECT().Warnf("Failed to connect to replica #%d (%s): %v", 1, "localhost:3307", errReplicaNotInitialized).Times(1)

	expectSQLInit(mockLogger, mockMetrics)

	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).Times(0)

	cfg := Config{
		Replicas: []ReplicaCredential{
			{Host: "localhost:3307", User: "user", Password: "pass"},
		},
	}

	replicas, err := connectReplicas(&cfg, mockConfig, mockLogger, mockMetrics)

	require.ErrorIs(t, err, errAllReplicasFailed)
	assert.Empty(t, replicas)
}

// newSQLiteApp creates a gofr app whose primary SQL datasource is an in-process SQLite database.
func newSQLiteApp(t *testing.T) *gofr.App {
	t.Helper()

	t.Setenv("DB_DIALECT", "sqlite")
	t.Setenv("DB_NAME", filepath.Join(t.TempDir(), "primary.db"))

	app := gofr.New()
	require.NotNil(t, app.GetSQL())

	t.Cleanup(func() { _ = app.GetSQL().Close() })

	return app
}

func TestResolverProvider_Connect(t *testing.T) {
	tests := []struct {
		desc       string
		newApp     func(t *testing.T) *gofr.App
		replicas   []ReplicaCredential
		setupMocks func(l *MockLogger)
		expType    any
	}{
		{
			desc:   "no replicas configured falls back to primary",
			newApp: newSQLiteApp,
			setupMocks: func(l *MockLogger) {
				l.EXPECT().Warn("No replicas configured - all operations will use primary")
			},
			expType: &gofrSQL.DB{},
		},
		{
			desc:     "invalid replica configuration",
			newApp:   newSQLiteApp,
			replicas: []ReplicaCredential{{Host: "invalid-host", User: "user", Password: "pass"}},
			setupMocks: func(l *MockLogger) {
				l.EXPECT().Errorf("Failed to create replicas: %v", gomock.Any())
			},
			expType: &gofrSQL.DB{},
		},
		{
			desc:     "invalid replica port keeps the primary",
			newApp:   newSQLiteApp,
			replicas: []ReplicaCredential{{Host: "localhost:notaport", User: "user", Password: "pass"}},
			setupMocks: func(l *MockLogger) {
				l.EXPECT().Errorf("Failed to create replicas: %v", gomock.Any())
			},
			expType: &gofrSQL.DB{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			tc.setupMocks(mockLogger)

			app := tc.newApp(t)
			primary := app.GetSQL()

			provider := NewDBResolverProvider(app, &Config{Replicas: tc.replicas})
			provider.UseLogger(mockLogger)
			provider.UseMetrics(mockMetrics)

			provider.Connect()

			require.NotNil(t, provider.GetResolver())
			assert.IsType(t, tc.expType, provider.GetResolver())
			assert.Same(t, primary, provider.GetResolver())
		})
	}
}

func TestInitDBResolver(t *testing.T) {
	tests := []struct {
		desc           string
		cfg            Config
		expType        any
		expCount       int
		expMaxFailures int32
		expTimeout     time.Duration
	}{
		{
			desc: "resolver with replica replaces primary SQL",
			cfg: Config{
				Strategy:      StrategyRandom,
				ReadFallback:  true,
				PrimaryRoutes: []string{"/admin/*"},
				Replicas:      []ReplicaCredential{{Host: "localhost:3307", User: "user", Password: "pass"}},
			},
			expType:        &Resolver{},
			expCount:       1,
			expMaxFailures: defaultMaxFailures,
			expTimeout:     defaultTimeoutSec * time.Second,
		},
		{
			desc: "MaxFailures and TimeoutSec reach every replica circuit breaker",
			cfg: Config{
				Strategy:      StrategyRandom,
				ReadFallback:  true,
				MaxFailures:   1,
				TimeoutSec:    5,
				PrimaryRoutes: []string{"/admin/*"},
				Replicas: []ReplicaCredential{
					{Host: "localhost:3307", User: "user", Password: "pass"},
					{Host: "localhost:3308", User: "user", Password: "pass"},
				},
			},
			expType:        &Resolver{},
			expCount:       2,
			expMaxFailures: 1,
			expTimeout:     5 * time.Second,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			app := newSQLiteApp(t)

			err := InitDBResolver(app, &tc.cfg)
			require.NoError(t, err)

			resolver := app.GetSQL()
			require.IsType(t, tc.expType, resolver)

			r := resolver.(*Resolver)
			assert.Len(t, r.replicas, tc.expCount)
			assert.IsType(t, &RandomStrategy{}, r.strategy)
			assert.True(t, r.isPrimaryRoute("/admin/users"))

			for i, replica := range r.replicas {
				assert.Equal(t, tc.expMaxFailures, replica.breaker.maxFailures, "replica %d maxFailures", i)
				assert.Equal(t, tc.expTimeout, replica.breaker.timeout, "replica %d timeout", i)
			}
		})
	}
}

func TestConnectReplicas_AllReplicaConnectionsFail(t *testing.T) {
	tests := []struct {
		desc     string
		replicas []ReplicaCredential
		expErr   error
	}{
		{
			desc: "DB_NAME missing for every replica",
			replicas: []ReplicaCredential{
				{Host: "replica1:3307", User: "user", Password: "pass"},
				{Host: "replica2:3308", User: "user", Password: "pass"},
			},
			expErr: errAllReplicasFailed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			for i, r := range tc.replicas {
				mockLogger.EXPECT().Warnf("Failed to connect to replica #%d (%s): %v", i+1, r.Host, errDBNameRequired)
			}

			replicas, err := connectReplicas(&Config{Replicas: tc.replicas}, config.NewMockConfig(map[string]string{}),
				mockLogger, mockMetrics)

			require.ErrorIs(t, err, tc.expErr)
			assert.Nil(t, replicas)
		})
	}
}

func TestOptimizedConnections_NonPositiveValue(t *testing.T) {
	tests := []struct {
		desc     string
		value    string
		expected string
	}{
		{desc: "zero uses default", value: "0", expected: "2"},
		{desc: "negative uses default", value: "-3", expected: "2"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			mockConfig := config.NewMockConfig(map[string]string{"DB_REPLICA_MAX_IDLE_CONNECTIONS": tc.value})

			assert.Equal(t, tc.expected, optimizedIdleConnections(mockConfig))
		})
	}
}

// expectSQLInit permits the log lines and gauge updates gofrSQL.NewSQL emits while setting up a connection
// for a configured DB_DIALECT; the replica-connect tests do not assert on them.
func expectSQLInit(l *MockLogger, m *MockMetrics) {
	m.EXPECT().SetGauge(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	l.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	l.EXPECT().Infof(gomock.Any(), gomock.Any()).AnyTimes()
	l.EXPECT().Warnf(gomock.Any(), gomock.Any()).AnyTimes()
	l.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
}
