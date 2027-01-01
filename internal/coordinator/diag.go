// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-mtec2mqtt/internal/diag"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// commandFollow is how long a command report stays open after the
// failure before it reads the register back. A test shortens it.
var commandFollow = 3 * time.Second

// commandHistory is the log before the failure a command report starts
// with: the command's arrival and its write attempts.
const commandHistory = 30 * time.Second

// pollFailAfter is how many failed reads of one group in a row make a
// connection report. The reader goes on after a failed cluster and the
// next tick reads again, so one failed cycle (a cluster that timed out in
// the watchdog's reconnect window) is not yet worth a report; two are.
const pollFailAfter = 2

// diagState is the coordinator's part of the diagnostic reports: the
// attempts that become connection reports, the open command report, the
// inverter's identity and the last values the device profile and the
// learn recording read.
type diagState struct {
	reports *diagreport.Store
	startup *diag.Startup
	traffic *diag.Traffic
	// link reports the Modbus connect, the watchdog's reconnects and the
	// STATIC read (each failure already waited out a backoff, so the
	// first of a run is a report); polls the group reads.
	link, polls *diag.Attempts
	// ids are the configuration's identifying values.
	ids []string
	// probe runs the unit-id probe; nil runs none. probed is set once it
	// ran: it runs once per process.
	probe  func(context.Context) diagreport.Finding
	probed bool

	commandOpen      atomic.Bool
	unmappedReported atomic.Bool

	mu        sync.Mutex
	serial    string
	firmware  string
	equipment string
	// values are the last processed values by output key, as text;
	// unmapped the raw value of a value-mapped register the catalogue
	// has no label for.
	values    map[string]string
	unmapped  map[string]string
	watchers  map[int]func([]valueChange)
	nextWatch int
}

// valueChange is one value that differs from the poll before.
type valueChange struct{ key, from, to string }

// initDiag sets up the coordinator's report state from its deps.
func (c *Coordinator) initDiag() {
	d := &c.deps
	s := &c.diag
	s.reports, s.startup, s.traffic, s.ids, s.probe = d.Reports, d.Startup, d.Traffic, d.Identifiers, d.Probe
	s.values, s.unmapped = map[string]string{}, map[string]string{}
	s.link = &diag.Attempts{Store: d.Reports, FailAfter: 1, Traffic: d.Traffic, Now: d.Now, Identify: c.identify}
	s.polls = &diag.Attempts{Store: d.Reports, FailAfter: pollFailAfter, Traffic: d.Traffic, Now: d.Now, Identify: c.identify}
}

// identify names the configuration's identifiers and the serial in rec.
func (c *Coordinator) identify(rec *diagreport.Recorder) {
	rec.Identify("config", c.diag.ids...)
	c.diag.mu.Lock()
	serial := c.diag.serial
	c.diag.mu.Unlock()
	if serial != "" {
		rec.Identify("device", serial)
	}
}

// linkStep records one outcome of the Modbus link (connect, reconnect,
// STATIC read): as a step of the start report while it is open — whose
// first failure finishes it —, else as a connection attempt. A call the
// caller's context ended records nothing.
func (c *Coordinator) linkStep(ctx context.Context, step string, start time.Time, err error, findings ...diagreport.Finding) {
	if err != nil && endedByCaller(ctx, err) {
		return
	}
	if rec := c.diag.startup.Recorder(); rec != nil {
		for _, f := range findings {
			rec.Finding(f)
		}
		st := rec.Step(step, diagreport.Attr{Key: "duration", Value: c.deps.Now().Sub(start).Round(time.Millisecond).String()})
		st.End(err)
		if err != nil {
			c.identify(rec)
			c.diag.startup.Finish(err)
			c.diag.link.Reported(step, true)
		}
		return
	}
	if c.diag.reports == nil {
		return
	}
	c.diag.link.Attempt(diag.Attempt{Step: step, Identifiers: c.diag.ids, Quiet: true})(diag.Outcome{Err: err, Findings: findings})
}

// finishStartup ends the start report after the STATIC read succeeded.
func (c *Coordinator) finishStartup() {
	if rec := c.diag.startup.Recorder(); rec != nil {
		c.identify(rec)
	}
	c.diag.startup.Finish(nil)
}

// pollStep records one group read as a connection attempt.
func (c *Coordinator) pollStep(group registers.Group, every time.Duration, err error) {
	if c.diag.reports == nil {
		return
	}
	c.diag.polls.Attempt(diag.Attempt{Step: "poll " + string(group), Identifiers: c.diag.ids, Quiet: true})(diag.Outcome{
		Err: err, Attrs: []diagreport.Attr{{Key: "loop", Value: string(group)}, {Key: "interval", Value: every.String()}},
	})
}

// unitProbe runs the unit-id probe once per process, when err is one it
// can explain. The bridge's own connection is closed first, so the
// gateway never sees two clients; the caller reconnects.
func (c *Coordinator) unitProbe(ctx context.Context, err error) []diagreport.Finding {
	if c.diag.probe == nil || c.diag.probed || !diag.WantsProbe(err) {
		return nil
	}
	c.diag.probed = true
	_ = c.deps.Modbus.Close()
	f := c.diag.probe(ctx)
	answering := ""
	for _, a := range f.Attrs {
		if a.Key == "answering" {
			answering = a.Value
		}
	}
	c.deps.Logger.Warn("coordinator.unit_probe",
		slog.String("result", string(f.Result)),
		slog.String("detail", f.Detail),
		slog.String("answering", answering))
	return []diagreport.Finding{f}
}

// noteIdentity keeps the inverter's identity for the reports.
func (c *Coordinator) noteIdentity(serial, firmware, equipment string) {
	c.diag.mu.Lock()
	c.diag.serial, c.diag.firmware, c.diag.equipment = serial, firmware, equipment
	c.diag.mu.Unlock()
}

// noteValues keeps a group's processed values and the unmapped raw
// values, and hands the changes to the learn recordings.
func (c *Coordinator) noteValues(raw, processed map[string]any) {
	var changes []valueChange
	c.diag.mu.Lock()
	for key, v := range processed {
		text := fmt.Sprint(v)
		if old, ok := c.diag.values[key]; ok && old != text {
			changes = append(changes, valueChange{key: key, from: old, to: text})
		}
		c.diag.values[key] = text
	}
	for key, v := range raw {
		reg := findRegisterByOutputKey(c.deps.Catalog, key)
		if reg == nil || reg.HassValueItems == nil || v == nil {
			continue
		}
		if _, un := decodeCode(v, reg.HassValueItems); un != "" {
			c.diag.unmapped[key] = fmt.Sprint(v)
		} else {
			delete(c.diag.unmapped, key)
		}
	}
	fns := slices.Collect(maps.Values(c.diag.watchers))
	c.diag.mu.Unlock()
	if len(changes) == 0 {
		return
	}
	slices.SortFunc(changes, func(a, b valueChange) int {
		switch {
		case a.key < b.key:
			return -1
		case a.key > b.key:
			return 1
		}
		return 0
	})
	for _, fn := range fns {
		fn(changes)
	}
}

// watch registers fn for every poll's changes and returns the func that
// removes it.
func (c *Coordinator) watch(fn func([]valueChange)) func() {
	c.diag.mu.Lock()
	defer c.diag.mu.Unlock()
	if c.diag.watchers == nil {
		c.diag.watchers = map[int]func([]valueChange){}
	}
	c.diag.nextWatch++
	n := c.diag.nextWatch
	c.diag.watchers[n] = fn
	return func() {
		c.diag.mu.Lock()
		delete(c.diag.watchers, n)
		c.diag.mu.Unlock()
	}
}

// reportUnmapped cuts a device profile the first time the inverter
// reports a value the catalogue has no label for: the profile lists it as
// unknown, and the report's code is value-unmapped.
func (c *Coordinator) reportUnmapped() {
	if c.diag.reports == nil || !c.diag.unmappedReported.CompareAndSwap(false, true) {
		return
	}
	rec := c.diag.reports.Begin(diagreport.KindDevice, diagreport.Begin{Subject: diag.Subject, Trigger: "unmapped"})
	model, p := c.Onboarding().profile(rec)
	rec.SetModel(model)
	rec.SetDevice(p)
	rec.Finish(nil)
}

// reportCommand records a failed write: the request, the typed cause, the
// register read back after commandFollow, the Modbus requests and the log
// in between. One command report at a time.
func (c *Coordinator) reportCommand(ctx context.Context, req writeReq, err error) {
	if c.diag.reports == nil || err == nil || !c.diag.commandOpen.CompareAndSwap(false, true) {
		return
	}
	start := c.deps.Now()
	rec := c.diag.reports.Begin(diagreport.KindCommand, diagreport.Begin{
		Subject: diag.Subject, Model: c.model(), Trigger: "set", History: commandHistory, KeepLog: true,
	})
	c.identify(rec)
	attrs := []diagreport.Attr{
		{Key: "register", Value: req.mqttKey},
		{Key: "value", Value: req.value},
	}
	if req.topic != "" {
		attrs = append(attrs, diagreport.Attr{Key: "topic", Value: req.topic}, diagreport.Attr{Key: "payload", Value: req.payload})
	} else {
		attrs = append(attrs, diagreport.Attr{Key: "source", Value: "web"})
	}
	st := rec.Step(diag.StepCommand, attrs...)
	st.End(err)
	c.reporting.Go(func() {
		defer c.diag.commandOpen.Store(false)
		// The bridge that stops keeps the report, without the look back.
		select {
		case <-ctx.Done():
		case <-time.After(commandFollow):
			if s, ok := c.readback(ctx, req.mqttKey); ok {
				rec.Section(s)
			}
		}
		c.diag.traffic.AddTo(rec, start.Add(-commandHistory))
		rec.Finish(err)
	})
}

// readback reads the command's register once: what the inverter holds
// after the write, not what it physically did.
func (c *Coordinator) readback(ctx context.Context, mqttKey string) (diagreport.Section, bool) {
	reg := c.deps.Catalog.FindByMQTT(mqttKey)
	if reg == nil || !reg.IsModbus() {
		return diagreport.Section{}, false
	}
	sec := diagreport.Section{
		Source: "inverter", Title: "Register after the command",
		Text:  "The register as the inverter reported it once more after the command. It says what the inverter holds, not what it physically did.",
		Attrs: []diagreport.Attr{{Key: "register", Value: reg.Key}, {Key: "mqtt", Value: reg.MQTT}},
	}
	ctx, cancel := context.WithTimeout(ctx, c.deps.Cfg.ModbusTimeoutDuration()+time.Second)
	defer cancel()
	v, err := c.deps.Reader.ReadRegister(ctx, reg.Key)
	if err != nil {
		sec.Attrs = append(sec.Attrs, diagreport.Attr{Key: "error", Value: err.Error()})
		return sec, true
	}
	sec.Attrs = append(sec.Attrs,
		diagreport.Attr{Key: "raw", Value: fmt.Sprint(v)},
		diagreport.Attr{Key: "value", Value: fmt.Sprint(processOne(reg, v, c.deps.Cfg.Language))})
	return sec, true
}

// reportRefusal records a command the bridge refused before writing it:
// one it could not read, or one the full queue dropped.
func (c *Coordinator) reportRefusal(topic, payload, event, reason string) {
	if c.diag.reports == nil {
		return
	}
	rec := c.diag.reports.Begin(diagreport.KindCommand, diagreport.Begin{
		Subject: diag.Subject, Model: c.model(), Trigger: "set", History: commandHistory, KeepLog: true,
	})
	c.identify(rec)
	err := &diag.Refusal{Event: event}
	st := rec.Step(diag.StepCommand,
		diagreport.Attr{Key: "topic", Value: topic},
		diagreport.Attr{Key: "payload", Value: payload},
		diagreport.Attr{Key: "reason", Value: reason},
	)
	st.End(err)
	rec.Finish(err)
}

// model names the inverter's product type for the reports.
func (c *Coordinator) model() string {
	c.diag.mu.Lock()
	defer c.diag.mu.Unlock()
	if c.diag.equipment == "" || c.diag.equipment == "unknown" {
		return "M-TEC Energybutler"
	}
	return "M-TEC " + c.diag.equipment
}
