package exporters

import (
	"context"
	"testing"

	metricSdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"

	"gofr.dev/pkg/gofr/logging"
)

func TestRegister(t *testing.T) {
	called := 0

	Register("test-register", func(_ context.Context, _ *Config, _ Logger) (metricSdk.Reader, error) {
		called++
		return metricSdk.NewManualReader(), nil
	})

	b, ok := lookup("test-register")
	if !ok {
		t.Fatal("expected registered builder to be found via lookup")
	}

	if _, err := b(context.Background(), &Config{}, logging.NewMockLogger(logging.INFO)); err != nil {
		t.Fatalf("builder returned error: %v", err)
	}

	if called != 1 {
		t.Errorf("expected builder to be invoked once, got %d", called)
	}

	// Registering the same name overrides the previous builder.
	Register("test-register", func(_ context.Context, _ *Config, _ Logger) (metricSdk.Reader, error) {
		return metricSdk.NewManualReader(), nil
	})

	if _, ok := lookup("test-register"); !ok {
		t.Error("expected overridden builder to remain registered")
	}

	if _, ok := lookup("does-not-exist"); ok {
		t.Error("expected lookup of unknown name to fail")
	}
}

func TestRegister_normalizesName(t *testing.T) {
	t.Cleanup(func() {
		registryMu.Lock()
		defer registryMu.Unlock()

		delete(registry, "mixed-case-test")
		delete(registry, "  Mixed-Case-Test ")
	})

	called := 0

	Register("  Mixed-Case-Test ", func(_ context.Context, _ *Config, _ Logger) (metricSdk.Reader, error) {
		called++
		return metricSdk.NewManualReader(), nil
	})

	if _, ok := lookup("mixed-case-test"); !ok {
		t.Fatal("expected builder registered with a mixed-case name to be found by its normalized name")
	}

	r := pushReader(context.Background(), &Config{Exporter: "Mixed-Case-Test"}, logging.NewMockLogger(logging.INFO))
	if r == nil {
		t.Fatal("expected pushReader to resolve the mixed-case exporter")
	}

	if called != 1 {
		t.Errorf("expected builder to be invoked once, got %d", called)
	}
}

func TestRegisterResourceDetector_normalizesName(t *testing.T) {
	t.Cleanup(func() {
		registryMu.Lock()
		defer registryMu.Unlock()

		delete(detectors, "det-case-test")
		delete(detectors, " Det-Case-Test")
	})

	RegisterResourceDetector(" Det-Case-Test", detectorFunc(func(context.Context) (*resource.Resource, error) {
		return resource.Empty(), nil
	}))

	if _, ok := lookupDetector("det-case-test"); !ok {
		t.Fatal("expected detector registered with a mixed-case name to be found by its normalized name")
	}
}
