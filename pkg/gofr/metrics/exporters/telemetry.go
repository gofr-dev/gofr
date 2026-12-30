package exporters

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/google/uuid"

	"gofr.dev/pkg/gofr/version"
)

const (
	defaultTelemetryEndpoint = "https://gofr.dev/telemetry/v1/metrics"
	defaultAppName           = "gofr-app"
	requestTimeout           = 10 * time.Second
	// telemetrySource identifies the framework as the sender of a telemetry event.
	telemetrySource = "gofr-framework"
)

// TelemetryData represents the JSON telemetry payload.
type TelemetryData struct {
	Timestamp        string `json:"timestamp"`
	EventID          string `json:"event_id"`
	Source           string `json:"source"`
	ServiceName      string `json:"service_name,omitempty"`
	ServiceVersion   string `json:"service_version,omitempty"`
	RawDataSize      int    `json:"raw_data_size"`
	FrameworkVersion string `json:"framework_version,omitempty"`
	GoVersion        string `json:"go_version,omitempty"`
	OS               string `json:"os,omitempty"`
	Architecture     string `json:"architecture,omitempty"`
	StartupTime      string `json:"startup_time,omitempty"`
}

// SendFrameworkStartupTelemetry sends telemetry data.
func SendFrameworkStartupTelemetry(appName, appVersion string) {
	// The ping runs in its own goroutine so app start never waits on the network.
	sendStartupTelemetry(appName, appVersion, defaultTelemetryEndpoint, func(f func()) { go f() })
}

// sendStartupTelemetry applies the opt-out and hands the send to launch; endpoint and launch are seams for tests.
func sendStartupTelemetry(appName, appVersion, endpoint string, launch func(func())) {
	if os.Getenv("GOFR_TELEMETRY") == "false" {
		return
	}

	launch(func() { sendTelemetryData(appName, appVersion, endpoint) })
}

func sendTelemetryData(appName, appVersion, endpoint string) {
	if appName == "" {
		appName = defaultAppName
	}

	if appVersion == "" {
		appVersion = "unknown"
	}

	now := time.Now().UTC()

	data := TelemetryData{
		Timestamp:        now.Format(time.RFC3339),
		EventID:          uuid.New().String(),
		Source:           telemetrySource,
		ServiceName:      appName,
		ServiceVersion:   appVersion,
		RawDataSize:      0,
		FrameworkVersion: version.Framework,
		GoVersion:        runtime.Version(),
		OS:               runtime.GOOS,
		Architecture:     runtime.GOARCH,
		StartupTime:      now.Format(time.RFC3339),
	}

	sendToEndpoint(&data, endpoint)
}

func sendToEndpoint(data *TelemetryData, endpoint string) {
	jsonData, err := json.Marshal(data)
	if err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBuffer(jsonData))
	if err != nil {
		return
	}

	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}

	resp, err := client.Do(req)
	if err != nil {
		return
	}

	resp.Body.Close()
}
