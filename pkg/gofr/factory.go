package gofr

import (
	"os"
	"path/filepath"
	"strconv"

	"gofr.dev/pkg/gofr/ai/llm"
	"gofr.dev/pkg/gofr/cmd/terminal"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/http/middleware"
	"gofr.dev/pkg/gofr/internal/errhide"
	"gofr.dev/pkg/gofr/logging"
)

const cmdLogsFileMode = 0644

// New creates an HTTP Server Application and returns that App.
func New() *App {
	app := &App{}
	app.readConfig(false)
	app.container = container.NewContainer(app.Config)

	// Read before the servers are built: the gRPC server adds its interceptor only when this is on.
	// The switch is process-wide: an app only ever turns it on, so a later app that leaves it off
	// cannot change what an earlier app's clients receive.
	if readHideInternalErrors(app.Config, app.container.Logger) {
		errhide.Enable(true)
		errhide.SetLogger(app.container.Logger)
	}

	app.initTracer()
	app.initMetricsServer()
	app.initLLM()

	// HTTP Server
	port, err := strconv.Atoi(app.Config.Get("HTTP_PORT"))
	if err != nil || port <= 0 {
		port = defaultHTTPPort
	}

	app.httpServer = newHTTPServer(app.container, port, middleware.GetConfigs(app.Config, app.container.Logger))
	app.httpServer.certFile = app.Config.GetOrDefault("CERT_FILE", "")
	app.httpServer.keyFile = app.Config.GetOrDefault("KEY_FILE", "")
	app.httpServer.wsMaxMessageBytes = readWSMaxMessageBytes(app.Config, app.container.Logger)
	app.httpServer.staticFiles = make(map[string]string)

	// Note: Default routes (health, alive, favicon, swagger) are registered in httpServerSetup()
	// only when HTTP server actually starts. This prevents gRPC-only apps from starting HTTP server.

	// gRPC Server
	port, err = strconv.Atoi(app.Config.Get("GRPC_PORT"))
	if err != nil || port <= 0 {
		port = defaultGRPCPort
	}

	app.grpcServer, err = newGRPCServer(app.container, port, app.Config)

	// Continue without gRPC server rather than failing the entire app
	if err != nil {
		app.container.Logger.Errorf("failed to create gRPC server: %v", err)
	}

	app.subscriptionManager = newSubscriptionManager(app.container)

	// static file server
	currentWd, _ := os.Getwd()
	checkDirectory := filepath.Join(currentWd, defaultPublicStaticDir)

	if _, err = os.Stat(checkDirectory); err == nil {
		app.httpServer.staticFiles[checkDirectory] = "/static"
		app.httpRegistered = true
	}

	return app
}

// NewCMD creates a command-line application.
func NewCMD() *App {
	app := &App{}
	app.readConfig(true)
	app.container = container.NewContainer(nil)
	app.container.Logger = newCMDLogger(app.Config.Get("CMD_LOGS_FILE"))

	app.cmd = &cmd{
		out: terminal.New(),
	}

	app.container.Create(app.Config)
	app.initTracer()

	return app
}

// newCMDLogger returns the logger of a CMD app. It writes to the file at path. Without a usable file it
// writes only errors, to stderr, so that a failure is visible and the command's output stays clean.
func newCMDLogger(path string) logging.Logger {
	if path == "" {
		return logging.NewLogger(logging.ERROR)
	}

	// NewFileLogger discards the logs when it cannot open the file and does not say so.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, cmdLogsFileMode)
	if err != nil {
		logger := logging.NewLogger(logging.ERROR)
		logger.Errorf("could not open CMD_LOGS_FILE, only errors are logged, to stderr: %v", err)

		return logger
	}

	// Closed only after NewFileLogger has opened the path: closing a named pipe first can end its
	// reader, and the second open would then block.
	defer f.Close()

	return logging.NewFileLogger(path)
}

// initLLM registers an OpenAI-compatible LLM from configuration when LLM_PROVIDER is set, mirroring
// the zero-config wiring of Redis and SQL. The API key is read from <PROVIDER>_API_KEY. Call
// app.AddLLM to register a custom model or override this one.
func (a *App) initLLM() {
	provider := a.Config.Get("LLM_PROVIDER")
	if provider == "" {
		return
	}

	model := a.Config.Get("LLM_MODEL")
	if model == "" {
		a.container.Logger.Errorf("LLM_PROVIDER is set but LLM_MODEL is empty; skipping LLM setup")
		return
	}

	a.AddLLM(&llm.Client{
		Provider: llm.Provider(provider),
		Model:    model,
		BaseURL:  a.Config.Get("LLM_BASE_URL"),
	})
}

// initMetricsServer initializes the metrics server based on configuration.
// If METRICS_PORT is explicitly set to 0, the metrics server is disabled.
func (a *App) initMetricsServer() {
	metricsPortStr := a.Config.Get("METRICS_PORT")

	if metricsPortStr == "0" {
		a.container.Logger.Logf("Metrics server is disabled (METRICS_PORT=0)")
		return
	}

	port, err := strconv.Atoi(metricsPortStr)
	if err != nil || port <= 0 {
		port = defaultMetricPort
	}

	if !isPortAvailable(port) {
		a.container.Logger.Fatalf("metrics port %d is blocked or unreachable", port)
	}

	a.metricServer = newMetricServer(port)
	a.metricServer.healthCacheTTL = metricsHealthCacheTTL(a.Config)
}
