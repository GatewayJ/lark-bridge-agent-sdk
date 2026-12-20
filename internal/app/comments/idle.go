package comments

import "time"

// Only the event loop touches the timer. Settings changes preserve the time
// already spent waiting for output.
type idleTimer struct {
	timer      *time.Timer
	lastOutput time.Time
	duration   time.Duration
	deadline   <-chan time.Time
}

func (w *idleTimer) configure(d time.Duration) {
	w.duration = d
	if d <= 0 {
		w.stop()
		w.deadline = nil
		return
	}
	remaining := time.Until(w.lastOutput.Add(d))
	if w.timer == nil {
		w.timer = time.NewTimer(remaining)
	} else {
		w.timer.Reset(remaining)
	}
	w.deadline = w.timer.C
}

func (w *idleTimer) activity() {
	w.lastOutput = time.Now()
	if w.duration > 0 {
		w.timer.Reset(w.duration)
	}
}

func (w *idleTimer) stop() {
	if w.timer != nil {
		w.timer.Stop()
	}
}
