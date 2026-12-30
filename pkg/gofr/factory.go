package gofr

import (
	"fmt"
	"io"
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

// cmdLogger is the logger of a CMD app. Its log lines go to CMD_LOGS_FILE, or nowhere if that is not
// set, so the reason for a FATAL exit is also written to stderr, where the user of the command sees it.
type cmdLogger struct {
	logging.Logger
}

// newCMDLogger returns a cmdLogger that writes to the file at path, or discards the logs if path is
// empty or cannot be opened.
func newCMDLogger(path string) *cmdLogger {
	return &cmdLogger{Logger: logging.NewFileLogger(path)}
}

func (l *cmdLogger) Fatal(args ...any) {
	fmt.Fprintln(os.Stderr, args...)
	l.Logger.Fatal(args...)
}

func (l *cmdLogger) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	l.Logger.Fatalf(format, args...)
}

// Close closes the log file. App closes the logger through io.Closer, which the embedded interface
// does not include.
func (l *cmdLogger) Close() error {
	if closer, ok := l.Logger.(io.Closer); ok {
		return closer.Close()
	}

	return nil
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
