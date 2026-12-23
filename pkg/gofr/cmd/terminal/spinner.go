package terminal

import (
	"context"
	"sync"
	"time"
)

// Spinner is a TUI component that displays a loading spinner which can be used to
// denote a running background process.
type Spinner struct {
	// frames denote the frames of the spinner that displays in continiuation
	frames []string
	// fps is the speed at which the spinner frames are displayed
	fps time.Duration
	// outStream is the Output stream to which the spinner frames are printed onto
	outStream Output

	// ticker is the time.Ticker for the continuous time update for the spinner.
	ticker *time.Ticker
	// done is closed by Stop to end the spinner goroutine, stopOnce makes Stop safe to call
	// more than once, and wg lets Stop wait until the goroutine has printed its last frame.
	done     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

func NewDotSpinner(o Output) *Spinner {
	return &Spinner{
		frames:    []string{"⣾ ", "⣽ ", "⣻ ", "⢿ ", "⡿ ", "⣟ ", "⣯ ", "⣷ "},
		fps:       time.Second / 10,
		outStream: o,
	}
}

func NewPulseSpinner(o Output) *Spinner {
	return &Spinner{
		frames:    []string{"█", "▓", "▒", "░"},
		fps:       time.Second / 4,
		outStream: o,
	}
}

func NewGlobeSpinner(o Output) *Spinner {
	return &Spinner{
		frames:    []string{"🌍", "🌎", "🌏"},
		fps:       time.Second / 4,
		outStream: o,
	}
}

// Spin starts the spinner; it ends on Stop or when ctx is canceled. Calling it on a spinner that is
// already running restarts it.
func (s *Spinner) Spin(ctx context.Context) *Spinner {
	s.Stop() // end a running goroutine first; does nothing before the first Spin and after Stop

	t := time.NewTicker(s.fps)
	s.ticker = t
	done := make(chan struct{})
	s.done = done
	s.stopOnce = sync.Once{} // re-arm Stop so the spinner can be reused: Spin, Stop, Spin, Stop
	i := 0

	s.outStream.HideCursor()

	s.wg.Add(1)

	go func() {
		defer s.wg.Done()
		defer t.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-t.C:
				s.outStream.Print("\r")
				s.outStream.Printf("%s", s.frames[i%len(s.frames)])

				i++
			}
		}
	}()

	return s
}

// Stop ends the spinner goroutine, waits for it to exit so no frame is printed afterwards, and
// restores the cursor. It is safe to call more than once and after the context was canceled.
func (s *Spinner) Stop() {
	if s.done == nil {
		return // Spin was never called; do not use up stopOnce
	}

	s.stopOnce.Do(func() {
		close(s.done)
		s.wg.Wait()

		s.outStream.ClearLine()
		s.outStream.ShowCursor()
		s.outStream.CursorBack(1)
	})
}
