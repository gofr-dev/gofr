package terminal

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestSpinner(t *testing.T) {
	var (
		waitTime = 1 * time.Second
		ctx      = t.Context()
	)

	// Testing Dot spinner
	b := &bytes.Buffer{}
	out := &Out{out: b}
	spinner := NewDotSpinner(out)

	// Start the spinner
	spinner.Spin(ctx)

	// Let it run for a bit
	time.Sleep(waitTime)

	// Stop the spinner
	spinner.Stop()

	// Check if output contains spinner frames
	outputStr := b.String()
	assert.NotEmpty(t, outputStr)

	// Testing Globe Spinner
	b = &bytes.Buffer{}
	out = &Out{out: b}
	spinner = NewGlobeSpinner(out)

	// Start the spinner
	spinner.Spin(ctx)

	// Let it run for a bit
	time.Sleep(waitTime)

	// Stop the spinner
	spinner.Stop()

	// Check if output contains spinner frames
	outputStr = b.String()
	assert.NotEmpty(t, outputStr)

	// Testing Pulse Spinner
	b = &bytes.Buffer{}
	out = &Out{out: b}
	spinner = NewPulseSpinner(out)

	// Start the spinner
	spinner.Spin(ctx)

	// Let it run for a bit
	time.Sleep(waitTime)

	// Stop the spinner
	spinner.Stop()

	// Check if output contains spinner frames
	outputStr = b.String()
	fmt.Println(outputStr)
	assert.NotEmpty(t, outputStr)
}

// waitDone fails the test if the spinner goroutine has not exited. Old code never exited: Ticker.Stop
// does not close the channel the goroutine ranged over (and the type had no wg to wait on).
func waitDone(t *testing.T, s *Spinner) {
	t.Helper()

	exited := make(chan struct{})

	go func() {
		s.wg.Wait()
		close(exited)
	}()

	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("spinner goroutine did not exit")
	}
}

func TestSpinner_StopEndsGoroutine(t *testing.T) {
	b := &bytes.Buffer{}
	spinner := &Spinner{frames: []string{"a"}, fps: time.Millisecond, outStream: &Out{out: b}}

	spinner.Spin(t.Context())
	spinner.Stop()
	waitDone(t, spinner)

	// the goroutine has exited, so nothing more is printed after Stop returned
	n := b.Len()

	time.Sleep(20 * time.Millisecond)

	assert.Equal(t, n, b.Len())
}

func TestSpinner_ContextCancelEndsGoroutine(t *testing.T) {
	b := &bytes.Buffer{}
	spinner := &Spinner{frames: []string{"a"}, fps: time.Millisecond, outStream: &Out{out: b}}
	ctx, cancel := context.WithCancel(t.Context())

	spinner.Spin(ctx)
	cancel()
	waitDone(t, spinner)

	assert.NotPanics(t, spinner.Stop)
}

func TestSpinner_StopTwice(t *testing.T) {
	b := &bytes.Buffer{}
	spinner := NewDotSpinner(&Out{out: b})

	spinner.Spin(t.Context())

	assert.NotPanics(t, func() {
		spinner.Stop()
		spinner.Stop()
	})
}

// TestSpinner_Reuse: Spin, Stop, Spin, Stop must stop the goroutine and restore the cursor
// each time. On the old Once-guarded Stop (spinner.go) the second Stop was a no-op and the
// second goroutine kept printing, so wg.Wait below would never be satisfied.
func TestSpinner_Reuse(t *testing.T) {
	b := &bytes.Buffer{}
	spinner := NewDotSpinner(&Out{out: b})

	spinner.Stop() // before Spin: must not use up the Once

	for range 2 {
		spinner.Spin(t.Context())
		spinner.Stop()

		stopped := make(chan struct{})

		go func() {
			spinner.wg.Wait()
			close(stopped)
		}()

		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("spinner goroutine still running after Stop")
		}
	}
}

// TestSpinner_SpinTwice: a second Spin without a Stop must end the first goroutine, else Stop, which
// waits for every goroutine, never returns.
func TestSpinner_SpinTwice(t *testing.T) {
	b := &bytes.Buffer{}
	spinner := NewDotSpinner(&Out{out: b})

	spinner.Spin(t.Context())
	spinner.Spin(t.Context())

	stopped := make(chan struct{})

	go func() {
		spinner.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after two Spin calls")
	}
}

func TestSpinner_contextDone(t *testing.T) {
	b := &bytes.Buffer{}
	out := &Out{out: b}
	spinner := NewDotSpinner(out)
	ctx, cancel := context.WithCancel(t.Context())

	// start the spinner
	spinner.Spin(ctx)

	// let the spinner start spinning
	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case <-spinner.ticker.C:
		t.Error("ticker should have been stopped after cancel")
	case <-time.After(1 * time.Second):
		// successful case as ticker did not send a tick
		return
	}
}
