// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package diag

import (
	"strings"
	"sync"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
)

// Attempt names one attempt to reach the inverter, for the diagnostic
// reports: the step (connect, reconnect, static, a poll group), the
// identifiers the public variant hashes, and whether the step's first
// success is reported (Quiet: no).
type Attempt struct {
	Step        string
	Identifiers []string
	Quiet       bool
}

// Outcome is how an attempt ended: its error, the attributes its step
// reports, and the findings of a probe it ran.
type Outcome struct {
	Err      error
	Attrs    []diagreport.Attr
	Findings []diagreport.Finding
}

// failHistory is the log before the first failed attempt of a run that a
// failure report starts with.
const failHistory = 30 * time.Second

// Attempts turns the attempts into connection reports: one for a step's
// first outcome (trigger "start", unless Quiet), and one when a run of
// failures reaches FailAfter ("failure"). The attempts of a failing step
// and the ordinary successes record nothing.
//
// Each step is a run of its own, so one poll group's failures do not end
// another's. A report's log is the inverter's captured history since the
// run started — the coordinator and the Modbus client log "subject":
// inverter — and its messages the Modbus traffic of the same window.
type Attempts struct {
	// Store receives the reports; nil records nothing.
	Store *diagreport.Store
	// FailAfter is how many failures in a row make a failure report;
	// below 1 means 1.
	FailAfter int
	// Traffic, when set, adds the Modbus requests of the report's window.
	Traffic *Traffic
	// Identify, when set, names further identifiers in every report: the
	// serial once it is known.
	Identify func(*diagreport.Recorder)
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu    sync.Mutex
	steps map[string]*attemptState
}

type attemptState struct {
	reported     bool
	fails        int
	failedAt     time.Time
	failReported bool
}

func (a *Attempts) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Attempts) state(key string) *attemptState {
	if a.steps == nil {
		a.steps = map[string]*attemptState{}
	}
	st, ok := a.steps[key]
	if !ok {
		st = &attemptState{}
		a.steps[key] = st
	}
	return st
}

// Reported marks a step's current outcome as reported elsewhere — by the
// start report — so the run it belongs to gets no report of its own.
func (a *Attempts) Reported(step string, failed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.state(step)
	st.reported = true
	if failed {
		st.fails, st.failedAt, st.failReported = 1, a.now(), true
	}
}

// Attempt starts an attempt; the func it returns takes its outcome.
func (a *Attempts) Attempt(at Attempt) func(Outcome) {
	start := a.now()
	return func(o Outcome) {
		begin, ok := a.settle(at, start, o.Err)
		if !ok || a.Store == nil {
			return
		}
		begin.Subject = Subject
		rec := a.Store.Begin(diagreport.KindConnection, begin)
		if ids := NonEmpty(at.Identifiers); len(ids) > 0 {
			rec.Identify("config", ids...)
		}
		if a.Identify != nil {
			a.Identify(rec)
		}
		a.Traffic.AddTo(rec, a.now().Add(-begin.History))
		for _, f := range o.Findings {
			rec.Finding(f)
		}
		all := make([]diagreport.Attr, 0, 1+len(o.Attrs))
		all = append(all, diagreport.Attr{Key: "duration", Value: a.now().Sub(start).Round(time.Millisecond).String()})
		st := rec.Step(at.Step, append(all, o.Attrs...)...)
		st.End(o.Err)
		rec.Finish(o.Err)
	}
}

// settle records err's outcome for at and says whether it gets a report,
// and how it begins.
func (a *Attempts) settle(at Attempt, start time.Time, err error) (diagreport.Begin, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.state(at.Step)
	if err == nil {
		first := !st.reported
		st.fails, st.failReported, st.reported = 0, false, true
		if first && !at.Quiet {
			return diagreport.Begin{Trigger: "start", History: a.now().Sub(start) + time.Second}, true
		}
		return diagreport.Begin{}, false
	}
	if st.fails == 0 {
		st.failedAt = start
	}
	st.fails++
	if st.failReported || st.fails < max(a.FailAfter, 1) {
		return diagreport.Begin{}, false
	}
	trigger := "failure"
	if !st.reported && !at.Quiet {
		trigger = "start"
	}
	st.failReported, st.reported = true, true
	return diagreport.Begin{Trigger: trigger, History: a.now().Sub(st.failedAt) + failHistory, KeepLog: true}, true
}

// NonEmpty drops empty identifiers.
func NonEmpty(ids []string) []string {
	out := ids[:0:0]
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			out = append(out, id)
		}
	}
	return out
}
