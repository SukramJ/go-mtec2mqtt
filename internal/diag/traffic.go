// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package diag

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
	gomodbus "sukramj.dev/go-modbus"
	"sukramj.dev/go-modbus/protocol"
)

// trafficSize bounds the Modbus events a [Traffic] keeps: at one request
// per cluster and REFRESH_NOW 10 s, a few minutes of polling.
const trafficSize = 400

// Traffic keeps the newest Modbus events of the bridge's client as the
// messages a report shows: function, unit id, register range, result and
// duration — never a register value, in either direction (go-modbus's
// [gomodbus.Event] carries none) and never the inverter's address.
// Its Observe is the client's [gomodbus.Config.Observer].
type Traffic struct {
	mu   sync.Mutex
	ring []diagreport.Message
	next int
	full bool
}

// Observe records one event.
func (t *Traffic) Observe(ev gomodbus.Event) {
	m := Message(ev)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ring == nil {
		t.ring = make([]diagreport.Message, trafficSize)
	}
	t.ring[t.next] = m
	t.next = (t.next + 1) % len(t.ring)
	if t.next == 0 {
		t.full = true
	}
}

// Since returns the events from since on, oldest first.
func (t *Traffic) Since(since time.Time) []diagreport.Message {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []diagreport.Message
	add := func(ms []diagreport.Message) {
		for i := range ms {
			if !ms[i].At.IsZero() && !ms[i].At.Before(since) {
				out = append(out, ms[i])
			}
		}
	}
	if t.full {
		add(t.ring[t.next:])
	}
	add(t.ring[:t.next])
	return out
}

// AddTo adds the events from since on to rec.
func (t *Traffic) AddTo(rec *diagreport.Recorder, since time.Time) {
	ms := t.Since(since)
	for i := range ms {
		rec.Message(ms[i])
	}
}

// Message is an event as a report's message.
func Message(ev gomodbus.Event) diagreport.Message {
	m := diagreport.Message{
		At: ev.Start, Direction: "out", Channel: "modbus", Method: ev.Kind.String(),
		DurationMS: ev.Duration.Milliseconds(), Status: eventStatus(ev),
	}
	if ev.Kind == gomodbus.EventRequest {
		switch ev.Function {
		case protocol.FCReadHoldingRegisters:
			m.Method = "read_holding"
		case protocol.FCWriteSingleRegister:
			m.Method = "write_single"
		default:
			m.Method = fmt.Sprintf("fc_0x%02x", ev.Function)
		}
		m.Resource = "unit " + strconv.Itoa(int(ev.UnitID)) + " register " + strconv.Itoa(int(ev.Address)) +
			" count " + strconv.Itoa(int(ev.Quantity))
		m.Note = "tid " + strconv.Itoa(int(ev.TransactionID))
		if ev.Err != nil && ev.Sent {
			m.Note += ", sent"
		}
	}
	return m
}

// eventStatus is an event's result in a word or two.
func eventStatus(ev gomodbus.Event) string {
	switch {
	case ev.Err == nil:
		return "ok"
	case ev.Exception != 0:
		return fmt.Sprintf("exception 0x%02x", ev.Exception)
	case errors.Is(ev.Err, gomodbus.ErrUnitMismatch):
		return "unit-id mismatch"
	case errors.Is(ev.Err, gomodbus.ErrTIDMismatch):
		return "transaction-id mismatch"
	case errors.Is(ev.Err, gomodbus.ErrNotConnected):
		return "not connected"
	case isTimeout(ev.Err):
		return "timeout"
	case isClosed(ev.Err):
		return "closed"
	default:
		return "error"
	}
}
