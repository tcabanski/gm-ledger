// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
)

// ErrRunStopped is returned with the durable stopped result when an operator
// stop request ends generation.
var ErrRunStopped = errRunStopped

// ErrStopped aliases ErrRunStopped for callers treating stop as a terminal outcome.
var ErrStopped = errRunStopped

type stopWatch struct {
	app       *App
	runID     string
	signal    <-chan struct{}
	done      chan struct{}
	joined    chan struct{}
	requested atomic.Bool
	once      sync.Once
}

func startStopWatch(app *App, runID string, signal <-chan struct{}) *stopWatch {
	w := &stopWatch{
		app:    app,
		runID:  runID,
		signal: signal,
		done:   make(chan struct{}),
		joined: make(chan struct{}),
	}
	if signal == nil {
		close(w.joined)
		return w
	}
	// Consume an already-signaled channel before generation begins so a stop
	// accepted before the first call is deterministic.
	if w.observeSignal() {
		close(w.joined)
		return w
	}
	go func() {
		defer close(w.joined)
		select {
		case <-w.signal:
			w.observe()
		case <-w.done:
			w.observeSignal()
		}
	}()
	return w
}

func (w *stopWatch) observeSignal() bool {
	select {
	case <-w.signal:
		w.observe()
		return true
	default:
		return false
	}
}

func (w *stopWatch) observe() {
	if w.requested.Swap(true) {
		return
	}
	_ = w.app.markStopping(w.runID)
}

func (w *stopWatch) finish() bool {
	w.once.Do(func() {
		close(w.done)
		<-w.joined
	})
	return w.requested.Load()
}

// markStopping durably records an operator stop only while the stored run is
// still running. Reviewed, held, terminal or missing runs are never changed.
func (a *App) markStopping(runID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	current, err := a.load(runID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.Status != "running" {
		return nil
	}
	current.Status = "stopping"
	current.Reason = stopStoppingReason
	return a.save(&current, "stopped", current.Reason)
}

// finishStoppedRun reconciles the authoritative stored run after a stop
// request. It preserves active completed work and returns the stopped result
// with the sentinel stop error instead of overwriting it as a generic failure.
func finishStoppedRun(a *App, run *Run, stopRequested bool, genErr error) (Result, bool, error) {
	if !stopRequested && !errors.Is(genErr, errRunStopped) {
		return Result{}, false, nil
	}
	a.mu.Lock()
	current, err := a.load(run.ID)
	if err != nil {
		a.mu.Unlock()
		return Result{}, true, errors.New("private run state unavailable")
	}
	if current.Status != "stopping" && current.Status != "stopped" {
		a.mu.Unlock()
		return Result{}, false, nil
	}
	changed := current.Status != "stopped"
	current.Status = "stopped"
	if (unknownDocument(current) || unknownReceipt(current) || genErr != nil && !errors.Is(genErr, errRunStopped)) && !current.StopUncertain {
		current.StopUncertain = true
		changed = true
	}
	reason := stopStoppedReason
	if current.StopUncertain {
		reason = stopUncertainReason
	}
	if current.Reason != reason {
		current.Reason = reason
		changed = true
	}
	if changed {
		if err := a.save(&current, "stopped", current.Reason); err != nil {
			a.mu.Unlock()
			return Result{}, true, errors.New("stopped editorial state could not be saved")
		}
	}
	*run = current
	a.mu.Unlock()
	result, err := adapterResult(a, current)
	if err != nil {
		return Result{}, true, errors.New("stopped editorial result unavailable")
	}
	return result, true, ErrRunStopped
}
