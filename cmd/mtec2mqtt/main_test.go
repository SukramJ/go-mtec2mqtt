// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
	"sukramj.dev/go-hamqtt/publisher"
	"sukramj.dev/go-mqtt"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/coordinator"
	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
	"github.com/SukramJ/go-mtec2mqtt/internal/state"
	"github.com/SukramJ/go-mtec2mqtt/internal/web"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// flakyStarter fails the first `failures` Start attempts, then
// succeeds — a broker that is still booting when the daemon starts.
type flakyStarter struct {
	failures int
	calls    int
}

func (s *flakyStarter) Start(context.Context) error {
	s.calls++
	if s.calls <= s.failures {
		return errors.New("injected: connection refused")
	}
	return nil
}

// TestStartMQTTRetriesUntilBrokerAccepts proves a transiently
// unavailable broker at boot (power-outage recovery) no longer kills
// the daemon: startMQTT keeps retrying until Start succeeds.
func TestStartMQTTRetriesUntilBrokerAccepts(t *testing.T) {
	t.Parallel()

	st := &flakyStarter{failures: 2}
	err := startMQTT(t.Context(), st, time.Millisecond, 4*time.Millisecond, discardLogger(), nil)
	if err != nil {
		t.Fatalf("startMQTT: %v, want success after retries", err)
	}
	if st.calls != 3 {
		t.Fatalf("starter saw %d attempts, want 3 (2 failures + 1 success)", st.calls)
	}
}

// TestStartMQTTStopsCleanlyOnCancel proves a shutdown signal during
// the connect-retry phase exits the loop with context.Canceled — and
// that main treats that as a clean stop, not a fatal error.
func TestStartMQTTStopsCleanlyOnCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // signal arrives while the broker is still unreachable
	st := &flakyStarter{failures: int(^uint(0) >> 1)}

	err := startMQTT(ctx, st, time.Millisecond, time.Millisecond, discardLogger(), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("startMQTT: %v, want context.Canceled", err)
	}
	if fatalErr(err) {
		t.Fatal("cancellation during startup must not be treated as fatal")
	}
}

// TestFatalErr pins the exit-code contract: only genuine failures are
// fatal; nil and (wrapped) context cancellation are clean stops.
func TestFatalErr(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"canceled", context.Canceled, false},
		{"wrapped canceled", fmt.Errorf("mtec2mqtt: mqtt start: %w", context.Canceled), false},
		{"real failure", errors.New("dial tcp: connection refused"), true},
	}
	for _, tc := range cases {
		if got := fatalErr(tc.err); got != tc.want {
			t.Errorf("%s: fatalErr = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestWillIsTheRuntimesOwnStatement: will and birth come from the one runtime.
//
// The birth and the will used to be two literals in run(): a topic
// string handed to mqtt.Will and the same string handed to a publish
// helper. They agreed, but nothing held them to it: with a will whose
// topic no published entity references, a hard crash writes where nothing
// reads it and every entity stays available forever, showing the last
// value it ever saw.
//
// There is now one statement. publisher.Config takes the topic.Layout the
// discovery side renders from and derives the status topic from its
// Bridge(); Will() hands back the topic, the payload, the QoS and the
// retain flag; run() copies all four into mqtt.TCPConfig.Will without
// writing any of them down. This asserts the values that reach CONNECT.
//
// What it cannot assert is that run() uses them rather than a literal of
// its own — that is a property of eleven lines of wiring in a function
// that dials a broker. It is stated here so the gap is on the record.
func TestWillIsTheRuntimesOwnStatement(t *testing.T) {
	t.Parallel()

	rt := publisher.New(nopTransport{}, publisher.Config{
		Prefix: "homeassistant",
		Layout: hass.NewLayout("MTEC"),
		QoS:    coordinator.DiscoveryQoS,
		Logger: discardLogger(),
	})
	will, err := rt.Will()
	if err != nil {
		t.Fatalf("Will() = %v", err)
	}
	if will.Topic != hass.ConnectedTopic("MTEC") || will.Topic != "MTEC/connected" {
		t.Errorf("will topic = %q, want %q — the will and the 100 entities' "+
			"availability_topic must be one string", will.Topic, hass.ConnectedTopic("MTEC"))
	}
	// mqtt-smarthome 2.0 §3.1: the will sets `connected` to 0.
	if string(will.Payload) != publisher.ConnectedPayloadDown {
		t.Errorf("will payload = %q, want %q", will.Payload, "0")
	}
	if !will.Retain {
		t.Error("will retain = false — an unretained marker tells nothing to a " +
			"Home Assistant that subscribes after the crash, which is exactly when it needs telling")
	}
	if mqtt.QoS(will.QoS) != mqtt.QoS0 {
		t.Errorf("will qos = %v, want QoS0", will.QoS)
	}
	// The runtime derives the status topic from the Layout rather than
	// taking a literal, and refuses a disagreement. Asserted because it is
	// the property that makes the rest of this test more than a tautology.
	layout := hass.NewLayout("MTEC")
	if rt.BridgeTopic() != layout.Bridge() {
		t.Errorf("BridgeTopic() = %q, Layout.Bridge() = %q", rt.BridgeTopic(), layout.Bridge())
	}
}

// nopTransport is a publisher.Transport that reaches no broker. The test
// above reads configuration back out of a Runtime; it publishes nothing.
type nopTransport struct{}

func (nopTransport) Publish(context.Context, string, []byte, byte, bool) error { return nil }
func (nopTransport) Subscribe(context.Context, string, byte, publisher.Handler) error {
	return nil
}
func (nopTransport) Unsubscribe(context.Context, string) error { return nil }

// TestConnectedTopicIsNotInTheDiscoveryTree pins the string this daemon
// wills, announces and buries itself on: `<name>/connected` since 2.0.0
// (mqtt-smarthome 2.0), `<root>/bridge/status` in 1.10 and 1.11, and
// "<hass_base>/status/lwt" before that — inside Home Assistant's own birth
// tree, one level under the topic this same daemon subscribes to. It is in
// the daemon's own tree, and it is read from the same function the
// discovery builder points 100 entities at, so the publisher and the
// declaration cannot drift.
func TestConnectedTopicIsNotInTheDiscoveryTree(t *testing.T) {
	t.Parallel()

	const mqttRoot, hassBase = "MTEC", "homeassistant"
	got := hass.ConnectedTopic(mqttRoot)
	if got != "MTEC/connected" {
		t.Errorf("ConnectedTopic(%q) = %q, want MTEC/connected", mqttRoot, got)
	}
	if got == hassBase+"/status/lwt" || got == mqttRoot+"/bridge/status" {
		t.Error("the status topic is still one of the pre-2.0 ones")
	}
	if strings.HasPrefix(got, hassBase+"/") {
		t.Errorf("%q is under the Home Assistant discovery prefix", got)
	}
	if !strings.HasPrefix(got, mqttRoot+"/") {
		t.Errorf("%q is not under the daemon's own publish root", got)
	}
}

// TestInstanceInfoCarriesTheProjectFields pins the project's own
// `<name>/info` fields beside the ones the library answers.
func TestInstanceInfoCarriesTheProjectFields(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{ModbusIP: "192.168.1.5", ModbusPort: 5743, HASSEnable: true}
	got := instanceInfo(cfg)
	if got["modbus"] != "192.168.1.5:5743" || got["ha_discovery"] != true || len(got) != 2 {
		t.Errorf("instanceInfo = %v", got)
	}
}

// connectedClient is a real go-mqtt client's PublishSize with a CONNACK
// that advertised a Maximum Packet Size.
type connectedClient struct {
	*mqtt.TCPClient
	max uint32
}

func (c connectedClient) ConnectResult() (mqtt.ConnectResult, bool) {
	return mqtt.ConnectResult{MaximumPacketSize: c.max}, true
}

// TestPacketHooksAreTheClientsOwn pins the device-document preflight's
// wiring: both hooks come from one client, the size is go-mqtt's own
// PublishSize (not an estimate), and an unconnected client reports no
// limit, which skips the preflight.
func TestPacketHooksAreTheClientsOwn(t *testing.T) {
	t.Parallel()

	client := mqtt.NewTCPClient(mqtt.TCPConfig{BrokerURL: "tcp://127.0.0.1:1883"})
	maxPacket, publishSize := packetHooks(client)
	if maxPacket == nil || publishSize == nil {
		t.Fatal("packetHooks returned a nil hook; the coordinator would skip the preflight")
	}
	if limit, known := maxPacket(); known {
		t.Errorf("an unconnected client reported a limit of %d", limit)
	}
	const topic = "homeassistant/device/mtec_x/config"
	payload := []byte(`{"components":{}}`)
	want, err := client.PublishSize(topic, payload, mqtt.QoS0)
	if err != nil {
		t.Fatalf("PublishSize: %v", err)
	}
	if got, err := publishSize(topic, payload, mqtt.QoS0); err != nil || got != want {
		t.Errorf("publishSize = %d, %v; want the client's own %d", got, err, want)
	}

	maxPacket, _ = packetHooks(connectedClient{TCPClient: client, max: 65535})
	if limit, known := maxPacket(); !known || limit != 65535 {
		t.Errorf("maxPacket = %d, %v; want the CONNACK's 65535", limit, known)
	}
}

// healthBackend answers the health route and nothing else.
type healthBackend struct{ web.Backend }

func (healthBackend) Health() state.Health { return state.Health{Status: "ok"} }

// The healthcheck asks the page from the bridge's own address, which
// WEB_ALLOWED_PEERS need not list.
func TestHealthcheckWithAllowedPeers(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	defer ts.Close()
	file := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(file, []byte("MODBUS_IP: 127.0.0.1\nMODBUS_PORT: 502\nMODBUS_TIMEOUT: 5\nMQTT_SERVER: localhost\nWEB_ENABLE: true\nWEB_BIND: "+
		strings.Replace(ts.Listener.Addr().String(), "127.0.0.1", "0.0.0.0", 1)+"\nWEB_ALLOWED_PEERS: [192.0.2.1]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(file, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = web.New(webConfig(cfg), healthBackend{}).Handler()
	ts.Start()
	if code := runHealthcheck(file); code != 0 {
		t.Errorf("exit %d, want 0", code)
	}

	cfg.WebBind = "192.168.1.5:8080"
	if own := netip.MustParsePrefix("192.168.1.5/32"); !slices.Contains(webPeers(cfg), own) {
		t.Errorf("peers %v lack the address in WEB_BIND, where the healthcheck asks from", webPeers(cfg))
	}
	cfg.WebAllowedPeers = nil
	if got := webPeers(cfg); got != nil {
		t.Errorf("peers without WEB_ALLOWED_PEERS = %v, want none, which means every address", got)
	}
}

// The report of a start that a refused configuration ended quotes the refused
// value; its public variant names neither the broker nor the account.
func TestFailedStartReportNamesNoBroker(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MTEC_DATA_DIR", dir)
	file := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(file, []byte("MODBUS_IP: 192.0.2.7\nMODBUS_PORT: 502\nMODBUS_TIMEOUT: 5\nMQTT_SERVER: nas-keller\nMQTT_LOGIN: ottilie\n"+
		"HASS_BIRTH_TOPIC: nas-keller/ottilie/#\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	capture := diagreport.NewCapture(slog.DiscardHandler, diagreport.CaptureOptions{Redactor: diagreport.NewRedactor()})
	if err := run(t.Context(), file, "", slog.New(capture), &slog.LevelVar{}, capture); err == nil {
		t.Fatal("the configuration was accepted")
	}

	store, err := diagreport.Open(diagreport.Options{Dir: filepath.Join(dir, "diagreports"), Capture: capture})
	if err != nil {
		t.Fatal(err)
	}
	list := store.List(diagreport.KindStartup)
	if len(list) != 1 {
		t.Fatalf("%d start reports, want 1", len(list))
	}
	r, err := store.Get(list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	full, err := r.JSON(diagreport.Full)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nas-keller", "ottilie"} {
		if !strings.Contains(string(full), name) {
			t.Errorf("the full report lacks %q, so this test shows nothing", name)
		}
		if strings.Contains(r.Issue(), name) {
			t.Errorf("the issue text names %q", name)
		}
	}
}
