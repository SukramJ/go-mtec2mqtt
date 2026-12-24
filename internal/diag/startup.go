// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package diag

import (
	"sync"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
)

// Startup is the start report, shared by main (config, catalogue,
// broker) and the coordinator (Modbus connect, STATIC read): it is
// finished once, by whichever step fails first or by the STATIC read
// that completes the start. A nil Startup records nothing.
type Startup struct {
	rec     *diagreport.Recorder
	traffic *Traffic
	begun   time.Time

	mu   sync.Mutex
	done bool
}

// NewStartup wraps the start report; rec nil records nothing. traffic,
// when set, adds the Modbus requests of the start when it finishes.
func NewStartup(rec *diagreport.Recorder, traffic *Traffic) *Startup {
	if rec == nil {
		return nil
	}
	return &Startup{rec: rec, traffic: traffic, begun: time.Now()}
}

// Recorder is the start report's recorder while it is open, else nil.
func (s *Startup) Recorder() *diagreport.Recorder {
	if !s.Open() {
		return nil
	}
	return s.rec
}

// Open reports whether the start report still records.
func (s *Startup) Open() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.done
}

// Finish ends the start report with err, once.
func (s *Startup) Finish(err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	s.mu.Unlock()
	s.traffic.AddTo(s.rec, s.begun)
	s.rec.Finish(err)
}
