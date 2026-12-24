// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
	"sukramj.dev/go-modbus/protocol"

	"github.com/SukramJ/go-mtec2mqtt/internal/diag"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// withReports wires a report store and a start report into c.
func withReports(t *testing.T, c *Coordinator) *diagreport.Store {
	t.Helper()
	store, err := diagreport.Open(diagreport.Options{
		Catalog: diag.Catalog(), Classifiers: []diagreport.Classifier{diag.Classify}, Describe: diag.Describe,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.deps.Reports = store
	c.deps.Startup = diag.NewStartup(store.Begin(diagreport.KindStartup, diagreport.Begin{Trigger: "start", Global: true}), nil)
	c.deps.Identifiers = diag.Identifiers(c.deps.Cfg)
	c.initDiag()
	return store
}

// report returns the newest report of kind, nil when there is none.
func report(t *testing.T, store *diagreport.Store, kind diagreport.Kind) *diagreport.Report {
	t.Helper()
	sums := store.List(kind)
	if len(sums) == 0 {
		return nil
	}
	rep, err := store.Get(sums[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func stepNames(r *diagreport.Report) []string {
	out := make([]string, 0, len(r.Steps))
	for _, s := range r.Steps {
		out = append(out, s.Name)
	}
	return out
}

// The STATIC read completes the start report, whose public variant hashes
// the serial and the inverter's address.
func TestStartReportCompletedByStatic(t *testing.T) {
	c, _, _, _ := buildDeps(t, false)
	store := withReports(t, c)
	runUntil(t, c, func() bool { return report(t, store, diagreport.KindStartup) != nil })
	rep := report(t, store, diagreport.KindStartup)
	if rep == nil || rep.Outcome != diagreport.OutcomeSucceeded {
		t.Fatalf("start report = %+v", rep)
	}
	if got := stepNames(rep); !slices.Equal(got, []string{diag.StepConnect, diag.StepStatic}) {
		t.Fatalf("steps = %v", got)
	}
	pub, err := rep.Public().JSON(diagreport.Public)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(pub), "MTEC-TEST-001") {
		t.Fatal("serial in clear text in the public variant")
	}
}

// #68: the inverter times out under MODBUS_SLAVE. The first failed STATIC
// read runs the unit-id probe with the bridge's own connection closed,
// ends the start report as modbus-unit-mismatch, and the next attempt
// reconnects first.
func TestStaticTimeoutRunsTheUnitProbe(t *testing.T) {
	c, reader, _, modbusStub := buildDeps(t, false)
	store := withReports(t, c)
	old := staticRetry
	staticRetry = 10 * time.Millisecond
	t.Cleanup(func() { staticRetry = old })
	reader.failReads[registers.GroupStatic] = fmt.Errorf("cluster start=10000 count=8: modbus: read header: %w", os.ErrDeadlineExceeded)
	probes := 0
	closedAtProbe := false
	c.diag.probe = func(context.Context) diagreport.Finding {
		probes++
		closedAtProbe = !modbusStub.IsConnected()
		return diagreport.Finding{
			Check: diag.CheckUnitProbe, Result: diagreport.FindingWarn, Detail: "unit id 255 answers, MODBUS_SLAVE is 247",
			Attrs: []diagreport.Attr{{Key: "answering", Value: "255"}},
		}
	}
	runUntil(t, c, func() bool { return modbusStub.connectCalls.Load() >= 2 })
	rep := report(t, store, diagreport.KindStartup)
	if rep == nil || rep.Diagnosis.Code != diag.CodeModbusUnitMismatch {
		t.Fatalf("start report = %+v", rep)
	}
	if probes != 1 || !closedAtProbe {
		t.Fatalf("probes = %d, closed during the probe = %v; want one probe on a closed connection", probes, closedAtProbe)
	}
	// The start report covered the first failure; the run of failures
	// that follows gets no connection report of its own.
	if n := len(store.List(diagreport.KindConnection)); n != 0 {
		t.Fatalf("connection reports = %d", n)
	}
}

// A failed write gets a command report with the register read back.
func TestCommandReportReadsBack(t *testing.T) {
	c, reader, _, _ := buildDeps(t, false)
	store := withReports(t, c)
	old := commandFollow
	commandFollow = time.Millisecond
	t.Cleanup(func() { commandFollow = old })
	reader.regs = map[string]any{"52000": 1}
	exc := &protocol.ExceptionError{Function: protocol.FCWriteSingleRegister, ExceptionCode: protocol.ExceptionIllegalDataValue}
	c.reportCommand(t.Context(), writeReq{mqttKey: "mode", value: "7", topic: "MTEC/set/X/config/mode", payload: "7"}, exc)
	deadline := time.Now().Add(5 * time.Second)
	for report(t, store, diagreport.KindCommand) == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	rep := report(t, store, diagreport.KindCommand)
	if rep == nil || rep.Diagnosis.Code != diag.CodeWriteRefused {
		t.Fatalf("command report = %+v", rep)
	}
	if len(rep.Sections) != 1 || !slices.Contains(rep.Sections[0].Attrs, diagreport.Attr{Key: "value", Value: "Eco"}) {
		t.Fatalf("sections = %+v", rep.Sections)
	}
}

func TestRefusalReports(t *testing.T) {
	c, _, _, _ := buildDeps(t, false)
	store := withReports(t, c)
	c.reportRefusal("MTEC/set/X/config/mode", `{"a":1}`, diag.EventSetRejected, "structured")
	rep := report(t, store, diagreport.KindCommand)
	if rep == nil || rep.Diagnosis.Code != diag.CodeCommandValueInvalid {
		t.Fatalf("report = %+v", rep)
	}
}

// The device profile covers every Modbus register; an enum value the
// catalogue has no label for is unknown coverage and value-unmapped.
func TestDeviceProfileCoverage(t *testing.T) {
	c, _, _, _ := buildDeps(t, true)
	store := withReports(t, c)
	c.noteIdentity("MTEC-TEST-001", "V1.27.52.20-V3.4.5.6", "8.0K-25A-3P")
	raw := map[string]any{"mode": 9, "grid_power": -500, "serial_no": "MTEC-TEST-001"}
	c.noteValues(raw, processValues(c.deps.Catalog, raw, "en"))
	c.reportUnmapped()
	rep := report(t, store, diagreport.KindDevice)
	if rep == nil || rep.Diagnosis.Code != diag.CodeValueUnmapped {
		t.Fatalf("device report = %+v", rep)
	}
	cov := map[string]diagreport.Coverage{}
	for _, cp := range rep.Device.Capabilities {
		cov[cp.Key] = cp.Coverage
	}
	want := map[string]diagreport.Coverage{
		"52000": diagreport.CoverageUnknown, "11000": diagreport.CoverageCurated, "10000": diagreport.CoverageCurated,
	}
	for k, v := range want {
		if cov[k] != v {
			t.Errorf("coverage of %s = %s, want %s", k, cov[k], v)
		}
	}
	for _, cp := range rep.Device.Capabilities {
		if cp.Key == "10000" && (cp.Mapping != "static/serial_no (mqtt only)" || len(cp.Entities) != 0) {
			t.Errorf("an MQTT-only register: mapping %q, entities %v", cp.Mapping, cp.Entities)
		}
	}
	if _, ok := cov["consumption"]; ok {
		t.Error("a pseudo-register is no capability of the device")
	}
	pub, err := rep.Public().JSON(diagreport.Public)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"MTEC-TEST-001", "127.0.0.1"} {
		if strings.Contains(string(pub), id) {
			t.Fatalf("%s in clear text in the public device profile", id)
		}
	}
	// Once per process.
	c.reportUnmapped()
	if n := len(store.List(diagreport.KindDevice)); n != 1 {
		t.Fatalf("device reports = %d", n)
	}
}

// The learn recording gets the changes between two polls.
func TestWatchFeedsChanges(t *testing.T) {
	c, _, _, _ := buildDeps(t, false)
	store := withReports(t, c)
	first := map[string]any{"mode": 0, "grid_power": -500}
	c.noteValues(first, processValues(c.deps.Catalog, first, "en"))
	rec := store.Begin(diagreport.KindRecording, diagreport.Begin{Subject: diag.Subject})
	baseline, interval, stop, err := c.Onboarding().Watch(t.Context(), "inverter", rec)
	if err != nil {
		t.Fatal(err)
	}
	rec.StartRecording(baseline, time.Minute, interval)
	next := map[string]any{"mode": 1, "grid_power": -500}
	c.noteValues(next, processValues(c.deps.Catalog, next, "en"))
	stop()
	c.noteValues(first, processValues(c.deps.Catalog, first, "en"))
	rec.StopRecording("user")
	rep := rec.Finish(nil)
	if len(rep.Recording.Changes) != 1 || rep.Recording.Changes[0].Key != "mode" || rep.Recording.Changes[0].To != "Eco" {
		t.Fatalf("changes = %+v", rep.Recording.Changes)
	}
	if _, _, _, err := c.Onboarding().Watch(t.Context(), "other", rec); err == nil {
		t.Fatal("an unknown device was accepted")
	}
}

// A known model whose every register is mapped — MQTT-only ones included,
// which have no Home Assistant hints on purpose — has no gap: the profile is ok, not
// device-partial.
func TestDeviceProfileWithoutGapIsOK(t *testing.T) {
	c, _, _, _ := buildDeps(t, true)
	store := withReports(t, c)
	c.noteIdentity("MTEC-TEST-001", "V1", "8.0K-25A-3P")
	raw := map[string]any{"mode": 1, "grid_power": -500, "serial_no": "MTEC-TEST-001"}
	c.noteValues(raw, processValues(c.deps.Catalog, raw, "en"))
	rec := store.Begin(diagreport.KindDevice, diagreport.Begin{Subject: diag.Subject})
	_, p := c.Onboarding().profile(rec)
	rec.SetDevice(p)
	rep := rec.Finish(nil)
	if rep.Diagnosis.Code != diagreport.CodeOK || rep.Device.Coverage[diagreport.CoverageGeneric] != 0 {
		t.Fatalf("diagnosis %s, coverage %v", rep.Diagnosis.Code, rep.Device.Coverage)
	}
}
