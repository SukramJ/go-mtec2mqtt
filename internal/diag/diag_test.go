// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package diag

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
	gomodbus "sukramj.dev/go-modbus"
	"sukramj.dev/go-modbus/modbustest"
	"sukramj.dev/go-modbus/protocol"
	"sukramj.dev/go-mqtt"
	mqttprotocol "sukramj.dev/go-mqtt/protocol"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
)

// newStore is a report store in memory with this bridge's classifier.
func newStore(t *testing.T, capture *diagreport.Capture) *diagreport.Store {
	t.Helper()
	s, err := diagreport.Open(diagreport.Options{
		Capture: capture, Catalog: Catalog(), Classifiers: []diagreport.Classifier{Classify}, Describe: Describe,
		Bridge: diagreport.Bridge{Name: "mtec2mqtt", Repository: Repository},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// classify records one failed step of kind and returns the report.
func classify(t *testing.T, kind diagreport.Kind, step string, err error, findings ...diagreport.Finding) *diagreport.Report {
	t.Helper()
	rec := newStore(t, nil).Begin(kind, diagreport.Begin{Subject: Subject})
	for _, f := range findings {
		rec.Finding(f)
	}
	rec.Step(step).End(err)
	return rec.Finish(err)
}

// client is a go-modbus client on srv with a short timeout.
func client(t *testing.T, srv *modbustest.Server, unit byte) *gomodbus.Client {
	t.Helper()
	c := gomodbus.New(gomodbus.Config{Host: srv.Host(), Port: srv.Port(), UnitID: unit, Timeout: 200 * time.Millisecond})
	if err := c.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// readErr is the error of one FC03 read against a server built by mk.
func readErr(t *testing.T, mk func(*modbustest.Server)) error {
	t.Helper()
	srv := modbustest.NewServer(t, modbustest.NewBank().Set(10000, 1).Handle)
	if mk != nil {
		mk(srv)
	}
	_, err := client(t, srv, 247).ReadHoldingRegisters(t.Context(), 10000, 1)
	if err == nil {
		t.Fatal("read succeeded")
	}
	return err
}

func exceptionServer(code byte) modbustest.Handler {
	return func([]byte) ([]byte, *protocol.ExceptionError) { return nil, modbustest.Exception(code) }
}

// The errors go-modbus really returns land on their codes.
func TestModbusCodesFromTheWire(t *testing.T) {
	illegal := func() error {
		srv := modbustest.NewServer(t, exceptionServer(protocol.ExceptionIllegalDataAddress))
		_, err := client(t, srv, 247).ReadHoldingRegisters(t.Context(), 10000, 8)
		return err
	}()
	busy := func() error {
		srv := modbustest.NewServer(t, exceptionServer(protocol.ExceptionSlaveDeviceBusy))
		_, err := client(t, srv, 247).ReadHoldingRegisters(t.Context(), 10000, 8)
		return err
	}()
	unit := readErr(t, func(s *modbustest.Server) {
		s.WithMutator(func(f []byte) []byte { f[6] = 255; return f })
	})
	timeout := readErr(t, func(s *modbustest.Server) { s.WithDelay(time.Second) })
	closed := readErr(t, func(s *modbustest.Server) {
		s.WithMutator(func(f []byte) []byte { return f[:7] }).WithCloseAfterReply()
	})
	refused := func() error {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		return gomodbus.New(gomodbus.Config{Host: "127.0.0.1", Port: port, UnitID: 247, Timeout: 200 * time.Millisecond}).Connect(t.Context())
	}()
	notConnected := func() error {
		_, err := gomodbus.New(gomodbus.Config{Host: "127.0.0.1", Port: 1, UnitID: 247}).ReadHoldingRegisters(t.Context(), 1, 1)
		return err
	}()
	probe := diagreport.Finding{Check: CheckUnitProbe, Result: diagreport.FindingWarn, Detail: "unit id 255 answers, MODBUS_SLAVE is 247"}

	for _, tc := range []struct {
		name     string
		kind     diagreport.Kind
		step     string
		err      error
		findings []diagreport.Finding
		want     diagreport.Code
	}{
		{"illegal address", diagreport.KindConnection, "poll config", illegal, nil, CodeModbusIllegalAddress},
		{"other exception", diagreport.KindConnection, "poll now_base", busy, nil, CodeModbusException},
		{"unit mismatch", diagreport.KindStartup, StepStatic, unit, nil, CodeModbusUnitMismatch},
		{"timeout", diagreport.KindStartup, StepStatic, timeout, nil, CodeModbusTimeout},
		{"timeout, probe found another unit", diagreport.KindStartup, StepStatic, timeout, []diagreport.Finding{probe}, CodeModbusUnitMismatch},
		{"closed", diagreport.KindConnection, "poll now_base", closed, nil, CodeModbusConnectionClosed},
		{"refused", diagreport.KindStartup, StepConnect, refused, nil, CodeModbusUnreachable},
		{"reconnect refused", diagreport.KindConnection, StepReconnect, refused, nil, CodeModbusUnreachable},
		{"not connected", diagreport.KindConnection, "poll day", notConnected, nil, CodeModbusUnreachable},
		{"tid mismatch", diagreport.KindConnection, "poll day", fmt.Errorf("x: %w", gomodbus.ErrTIDMismatch), nil, CodeModbusTIDMismatch},
		{"no serial", diagreport.KindStartup, StepStatic, fmt.Errorf("coordinator: STATIC read missing serial_no: %w", ErrIdentity), nil, CodeIdentityMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := classify(t, tc.kind, tc.step, tc.err, tc.findings...)
			if rep.Diagnosis.Code != tc.want {
				t.Fatalf("code = %s, want %s (err %v)", rep.Diagnosis.Code, tc.want, tc.err)
			}
		})
	}
}

func TestStartupAndCommandCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind diagreport.Kind
		step string
		err  error
		want diagreport.Code
	}{
		{"config", diagreport.KindStartup, StepConfig, &config.ValidationError{Issues: []string{"MODBUS_IP is required"}}, diagreport.CodeConfigInvalid},
		{"catalog missing", diagreport.KindStartup, StepCatalog, fmt.Errorf("no registers.yaml: %w", ErrCatalogMissing), CodeCatalogMissing},
		{"catalog invalid", diagreport.KindStartup, StepCatalog, errors.New("registers: line 3: unknown type"), CodeCatalogInvalid},
		{"broker refused", diagreport.KindStartup, StepMQTT, &mqtt.ReasonError{Code: mqttprotocol.NotAuthorized}, diagreport.CodeMQTTAuthRefused},
		{"broker tls", diagreport.KindStartup, StepMQTTTLS, errors.New("bad CA"), diagreport.CodeMQTTTLS},
		{"queue full", diagreport.KindCommand, StepCommand, &Refusal{Event: EventWriteQueueFull}, CodeCommandQueueFull},
		{"structured set", diagreport.KindCommand, StepCommand, &Refusal{Event: EventSetRejected}, CodeCommandValueInvalid},
		{"unknown register", diagreport.KindCommand, StepCommand, fmt.Errorf("%w: mqtt=%q", modbus.ErrUnknownRegister, "x"), CodeCommandTargetUnknown},
		{"read-only", diagreport.KindCommand, StepCommand, fmt.Errorf("%w: mqtt=%q", modbus.ErrNotWritable, "x"), CodeCommandTargetUnknown},
		{"bad value", diagreport.KindCommand, StepCommand, fmt.Errorf("%w: value", modbus.ErrValueParse), CodeCommandValueInvalid},
		{"write refused", diagreport.KindCommand, StepCommand, &protocol.ExceptionError{Function: 6, ExceptionCode: protocol.ExceptionIllegalDataValue}, CodeWriteRefused},
		{"write timeout", diagreport.KindCommand, StepCommand, fmt.Errorf("modbus: read header: %w", os.ErrDeadlineExceeded), CodeModbusTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classify(t, tc.kind, tc.step, tc.err).Diagnosis.Code; got != tc.want {
				t.Fatalf("code = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDeviceProfileWithUnmappedValue(t *testing.T) {
	rec := newStore(t, nil).Begin(diagreport.KindDevice, diagreport.Begin{Subject: Subject})
	rec.SetDevice(diagreport.DeviceProfile{Known: true, Capabilities: []diagreport.Capability{
		{Key: "10100", Name: "Inverter status", Coverage: diagreport.CoverageUnknown, Reason: "value 9 has no entry in hass_value_items"},
		{Key: "11000", Name: "Grid power", Coverage: diagreport.CoverageCurated},
	}})
	rep := rec.Finish(nil)
	if rep.Diagnosis.Code != CodeValueUnmapped || !strings.Contains(strings.Join(rep.Diagnosis.Evidence, " "), "10100") {
		t.Fatalf("diagnosis = %+v", rep.Diagnosis)
	}
}

// fakeUnit answers like the gateway of #68: unit 255 reads, every other
// unit id times out.
type fakeUnit struct {
	unit  byte
	dials *[]byte
}

func (f fakeUnit) Connect(context.Context) error { *f.dials = append(*f.dials, f.unit); return nil }
func (f fakeUnit) Close() error                  { return nil }

func (f fakeUnit) ReadHoldingRegisters(context.Context, uint16, uint16) ([]uint16, error) {
	if f.unit == 255 {
		return []uint16{1}, nil
	}
	return nil, fmt.Errorf("modbus: read header: %w", os.ErrDeadlineExceeded)
}

func TestUnitProbeFindsTheAnsweringUnit(t *testing.T) {
	var dials []byte
	f := Probe{
		Configured: 247, Address: 10000, Count: 8, Pause: time.Millisecond,
		Dial: func(u byte) Prober { return fakeUnit{unit: u, dials: &dials} },
	}.Run(t.Context())
	if f.Result != diagreport.FindingWarn || f.Detail != "unit id 255 answers, MODBUS_SLAVE is 247" {
		t.Fatalf("finding = %+v", f)
	}
	if !slices.Equal(dials, []byte{247, 252, 255, 1}) {
		t.Fatalf("dialled %v, want the configured unit first and each candidate once", dials)
	}
	rep := classify(t, diagreport.KindStartup, StepStatic, fmt.Errorf("x: %w", os.ErrDeadlineExceeded), f)
	if rep.Diagnosis.Code != CodeModbusUnitMismatch {
		t.Fatalf("code = %s", rep.Diagnosis.Code)
	}
}

// Against a real gateway double: only unit 255 is behind it, the others
// get exception 0x0B, which is no answer of a device.
func TestUnitProbeAgainstGateway(t *testing.T) {
	srv := modbustest.NewServer(t, modbustest.NewBank().Set(10000, 1).Handle).WithUnitID(255)
	f := Probe{Host: srv.Host(), Port: srv.Port(), Configured: 252, Timeout: time.Second, Address: 10000, Count: 1, Pause: time.Millisecond}.Run(t.Context())
	if f.Result != diagreport.FindingWarn || !strings.Contains(f.Detail, "unit id 255 answers") {
		t.Fatalf("finding = %+v", f)
	}
	ok := Probe{Host: srv.Host(), Port: srv.Port(), Configured: 255, Timeout: time.Second, Address: 10000, Count: 1, Pause: time.Millisecond}.Run(t.Context())
	if ok.Result != diagreport.FindingOK {
		t.Fatalf("configured unit answers, finding = %+v", ok)
	}
}

func TestUnitProbeWithoutConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	f := Probe{Host: "127.0.0.1", Port: port, Configured: 247, Timeout: 200 * time.Millisecond, Address: 10000, Count: 1, Pause: time.Millisecond}.Run(t.Context())
	if f.Result != diagreport.FindingFail || f.Detail != "no connection to the Modbus port" {
		t.Fatalf("finding = %+v", f)
	}
}

// The traffic carries the request heads, never a written value.
func TestTrafficCarriesNoValues(t *testing.T) {
	srv := modbustest.NewServer(t, modbustest.NewBank().Set(52000, 0).Handle)
	tr := &Traffic{}
	c := gomodbus.New(gomodbus.Config{Host: srv.Host(), Port: srv.Port(), UnitID: 247, Timeout: time.Second, Observer: tr.Observe})
	if err := c.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.WriteSingleRegister(t.Context(), 52000, 4321); err != nil {
		t.Fatal(err)
	}
	ms := tr.Since(time.Time{})
	if len(ms) != 2 || ms[0].Method != "connected" || ms[1].Method != "write_single" || ms[1].Status != "ok" {
		t.Fatalf("messages = %+v", ms)
	}
	text := fmt.Sprintf("%+v", ms)
	if strings.Contains(text, "4321") {
		t.Fatalf("a written value reached the messages: %s", text)
	}
	if strings.Contains(text, srv.Host()+":"+strconv.Itoa(srv.Port())) {
		t.Fatalf("the inverter's address reached the messages: %s", text)
	}
}

// Low-entropy fixtures, so a secret scanner does not mistake them.
const (
	fixturePassword = "fixture-mqtt-password"
	fixtureWebPass  = "fixture-web-password"
	fixtureIP       = "192.0.2.17"
	fixtureSerial   = "FIXTURESERIAL0001"
)

// A failure report with known secrets and identifiers in its log: no
// variant carries a secret, the public one no identifier in clear text.
func TestNoSecretInAnyVariant(t *testing.T) {
	cfg := &config.Config{ModbusIP: fixtureIP, MQTTServer: "broker.fixture.lan", MQTTPassword: fixturePassword, WebPassword: fixtureWebPass}
	red := diagreport.NewRedactor()
	red.AddSecretKey(SecretKeys...)
	red.AddSecret(Secrets(cfg)...)
	capture := diagreport.NewCapture(slog.DiscardHandler, diagreport.CaptureOptions{Redactor: red})
	store := newStore(t, capture)
	log := slog.New(capture).With(slog.String("subject", Subject))
	log.Warn("mqtt.connect", slog.String("password", fixturePassword), slog.String("broker", cfg.MQTTServer))
	log.Warn("coordinator.read_failed", slog.String("err", "dial tcp "+fixtureIP+":502: refused, login "+fixtureWebPass))
	log.Info("coordinator.static_initialised", slog.String("serial", fixtureSerial))

	a := &Attempts{Store: store, FailAfter: 1, Identify: func(r *diagreport.Recorder) { r.Identify("device", fixtureSerial) }}
	a.Attempt(Attempt{Step: StepReconnect, Identifiers: Identifiers(cfg)})(Outcome{
		Err: fmt.Errorf("modbus: dial %s:502: %w", fixtureIP, &net.OpError{Op: "dial", Err: errors.New("connection refused")}),
	})
	sums := store.List(diagreport.KindConnection)
	if len(sums) != 1 {
		t.Fatalf("reports = %d, want 1", len(sums))
	}
	rep, err := store.Get(sums[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Diagnosis.Code != CodeModbusUnreachable {
		t.Fatalf("code = %s", rep.Diagnosis.Code)
	}
	full, err := rep.JSON(diagreport.Full)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := rep.JSON(diagreport.Public)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range [][]byte{full, pub, []byte(rep.Markdown(diagreport.Public)), []byte(rep.Issue())} {
		for _, secret := range []string{fixturePassword, fixtureWebPass} {
			if strings.Contains(string(v), secret) {
				t.Fatalf("secret %q in a variant", secret)
			}
		}
	}
	if !strings.Contains(string(full), "static_initialised") {
		t.Fatal("the full variant lost the log")
	}
	for _, id := range []string{fixtureIP, fixtureSerial, "broker.fixture.lan"} {
		for _, v := range []string{string(pub), rep.Issue()} {
			if strings.Contains(v, id) {
				t.Fatalf("identifier %q in clear text in the public variant", id)
			}
		}
	}
}

func TestAttemptsReportOncePerRun(t *testing.T) {
	store := newStore(t, nil)
	a := &Attempts{Store: store, FailAfter: 2}
	fail := errors.New("modbus: x: " + os.ErrDeadlineExceeded.Error())
	for range 5 {
		a.Attempt(Attempt{Step: "poll now_base", Quiet: true})(Outcome{Err: fail})
	}
	a.Attempt(Attempt{Step: "poll now_base", Quiet: true})(Outcome{})
	a.Attempt(Attempt{Step: "poll now_base", Quiet: true})(Outcome{Err: fail})
	if n := len(store.List(diagreport.KindConnection)); n != 1 {
		t.Fatalf("reports = %d, want one per run of failures", n)
	}
	a.Attempt(Attempt{Step: "poll now_base", Quiet: true})(Outcome{Err: fail})
	if n := len(store.List(diagreport.KindConnection)); n != 2 {
		t.Fatalf("reports = %d, want a second run's report", n)
	}
	// A step whose failure the start report covered gets none.
	a.Reported(StepStatic, true)
	a.Attempt(Attempt{Step: StepStatic, Quiet: true})(Outcome{Err: fail})
	a.Attempt(Attempt{Step: StepStatic, Quiet: true})(Outcome{Err: fail})
	if n := len(store.List(diagreport.KindConnection)); n != 2 {
		t.Fatalf("reports = %d after a covered run", n)
	}
}

func TestDir(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"MTEC_DATA_DIR": "/data", "HOME": "/h"}, "/data/diagreports"},
		{map[string]string{"XDG_STATE_HOME": "/s", "HOME": "/h"}, "/s/mtec2mqtt/diagreports"},
		{map[string]string{"HOME": "/h"}, "/h/.local/state/mtec2mqtt/diagreports"},
		{map[string]string{}, ""},
	} {
		if got := Dir(env(tc.env)); got != filepathFromSlash(tc.want) {
			t.Errorf("Dir(%v) = %q, want %q", tc.env, got, tc.want)
		}
	}
}

func filepathFromSlash(p string) string { return filepath.FromSlash(p) }
