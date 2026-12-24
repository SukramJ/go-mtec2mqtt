// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"sukramj.dev/go-mqtt"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// This file pins the wire this daemon actually writes to: the state and
// command topic tree, the delivery guarantee of every publish, and that the
// state topic a config tells Home Assistant to read is the one the poll
// loop publishes to. A divergence leaves every entity pointing at a topic
// nobody publishes, permanently `unknown`, with nothing in the log.
//
// The golden is driven through the real builders over the real
// registers.yaml. Regenerate with:
//
//	go test ./internal/coordinator -run TestTopicGolden -update-topics-golden
//
// `state_topics_without_entity` lists what is published but read by no
// entity (the `static` group and unannotated registers).
var updateTopicsGolden = flag.Bool("update-topics-golden", false,
	"rewrite internal/coordinator/testdata/topics.json from the current builders")

const (
	goldenSerial    = "MT1234567890"
	goldenFirmware  = "1.2.3"
	goldenEquipment = "EB-10kW"
)

// topicGolden is the pinned topic tree. Every list is sorted.
type topicGolden struct {
	// StateTopics is every topic publishGroupOnce writes a value to,
	// across all catalog groups.
	StateTopics []string `json:"state_topics"`
	// DiscoveryBundleTopic is the ONE retained discovery message this
	// daemon writes.
	DiscoveryBundleTopic string `json:"discovery_bundle_topic"`
	// CommandTopics is every topic an entity tells Home Assistant to
	// write back to.
	CommandTopics []string `json:"command_topics"`
	// SubscribeFilters is what the daemon asks the broker for.
	SubscribeFilters []string `json:"subscribe_filters"`
	// StateTopicsWithoutEntity is published, but no entity reads it.
	StateTopicsWithoutEntity []string `json:"state_topics_without_entity"`
}

// realTopicCoordinator wires a Coordinator over the real catalog and the
// real discovery builder, with a reader that answers every group with
// every register in it. Nothing connects: the test drives the publish
// path directly.
func realTopicCoordinator(t *testing.T) (*Coordinator, *hass.Discovery, *stubMQTT, *registers.Map) {
	t.Helper()
	catalog, _, err := registers.Load("../../registers.yaml")
	if err != nil {
		t.Fatalf("load catalog: %v", err)
	}
	// The shipped defaults an untouched deployment runs with: topic root
	// "MTEC", discovery root "homeassistant", language "en".
	cfg, err := config.Load(strings.NewReader(`
MODBUS_IP: 127.0.0.1
MODBUS_PORT: 502
MODBUS_SLAVE: 247
MODBUS_TIMEOUT: 5
MQTT_SERVER: localhost
MQTT_PORT: 1883
MQTT_TOPIC: MTEC
HASS_ENABLE: true
`), nil)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	reader := newStubReader()
	for _, g := range catalog.Groups {
		data := map[string]any{}
		for _, r := range catalog.ByGroup(g) {
			// The value is irrelevant to a topic; 0 flows through every
			// formatter without being skipped.
			data[r.MQTT] = 0
		}
		reader.groupData[g] = data
	}

	mqttStub := newStubMQTT()
	virtual := hass.DefaultVirtualSwitches(cfg.ChargeActiveValue, cfg.DischargeActiveValue)
	discovery := hass.New(cfg.MQTTTopic, catalog, cfg.Language, virtual, cfg.DeviceName)
	discovery.Initialize(goldenSerial, goldenFirmware, goldenEquipment)

	deps := Deps{
		Cfg:     cfg,
		Catalog: catalog,
		Modbus:  &stubModbus{},
		Reader:  reader,
		MQTT:    mqttStub,
		HASS:    discovery,
		Virtual: virtual,
		Logger:  slog.New(slog.DiscardHandler),
		Now:     func() time.Time { return time.Date(2026, 5, 25, 14, 30, 45, 0, time.UTC) },
	}
	wirePlanes(t, &deps, mqttStub)
	c := New(deps)
	// What runStatic would have stored after the STATIC read. Every state
	// topic is keyed on it, exactly as in production.
	c.topicBase.Store(topicParts{root: cfg.MQTTTopic, serial: goldenSerial})
	// The device document, exactly as run() builds it after the STATIC
	// read; without it publishDiscovery publishes nothing.
	c.buildBundle()
	if c.haBundle == nil {
		t.Fatal("the real catalogue does not render a publishable device bundle")
	}
	return c, discovery, mqttStub, catalog
}

// publishEveryGroup runs one poll cycle per catalog group through the
// production publish path and returns what was published.
func publishEveryGroup(t *testing.T, c *Coordinator, catalog *registers.Map, stub *stubMQTT) []publishCall {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	for _, g := range catalog.Groups {
		c.publishGroupOnce(context.Background(), log, g)
	}
	pubs := stub.snapshotPublishes()
	if len(pubs) == 0 {
		t.Fatal("no state publishes — the poll path did not run")
	}
	return pubs
}

// discoveryStateTopics reads the state_topic out of each component of the
// device document, keyed by component key.
func discoveryStateTopics(t *testing.T, c *Coordinator) map[string]string {
	t.Helper()
	out := map[string]string{}
	for key := range c.haBundle.Components {
		st := c.haBundle.Components[key].StateTopic
		if st == "" {
			t.Errorf("%s has no state_topic", key)
			continue
		}
		out[key] = st
	}
	return out
}

// discoveryCommandTopics is the command_topic of every component that has
// one: what Home Assistant is told to write back to.
func discoveryCommandTopics(c *Coordinator) map[string]bool {
	out := map[string]bool{}
	for key := range c.haBundle.Components {
		if ct := c.haBundle.Components[key].CommandTopic; ct != "" {
			out[ct] = true
		}
	}
	return out
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// subscribeFilters asks the production code what it subscribes to, by
// running installInboundHandler. Nothing here re-derives a filter string,
// which would pin nothing.
func subscribeFilters(t *testing.T, c *Coordinator, stub *stubMQTT) []string {
	t.Helper()
	if err := c.installInboundHandler(context.Background()); err != nil {
		t.Fatalf("installInboundHandler: %v", err)
	}
	stub.mu.Lock()
	got := append([]string(nil), stub.subscribes...)
	stub.subscribes, stub.subscribeQoS = nil, nil
	stub.mu.Unlock()
	sort.Strings(got)
	return got
}

// TestTopicGolden pins the whole topic tree — state, config, command and
// the filters the daemon subscribes to — as produced by the real builders.
func TestTopicGolden(t *testing.T) {
	c, _, stub, catalog := realTopicCoordinator(t)

	stateSet := map[string]bool{}
	for _, p := range publishEveryGroup(t, c, catalog, stub) {
		stateSet[p.topic] = true
	}

	commandSet := discoveryCommandTopics(c)

	entityStateTopics := map[string]bool{}
	for _, st := range discoveryStateTopics(t, c) {
		entityStateTopics[st] = true
	}
	orphanState := map[string]bool{}
	for st := range stateSet {
		if !entityStateTopics[st] {
			orphanState[st] = true
		}
	}

	got := topicGolden{
		StateTopics:              sortedKeys(stateSet),
		DiscoveryBundleTopic:     c.haBundleTopic,
		CommandTopics:            sortedKeys(commandSet),
		SubscribeFilters:         subscribeFilters(t, c, stub),
		StateTopicsWithoutEntity: sortedKeys(orphanState),
	}

	path := filepath.Join("testdata", "topics.json")
	pretty, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	pretty = append(pretty, '\n')
	if *updateTopicsGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, pretty, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", path)
		return
	}
	raw, err := os.ReadFile(path) //nolint:gosec // fixed test fixture path
	if err != nil {
		t.Fatalf("read %s (regenerate with -update-topics-golden): %v", path, err)
	}
	var want topicGolden
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("golden topics.json is not valid json: %v", err)
	}
	diffTopicList(t, "state_topics", want.StateTopics, got.StateTopics)
	if want.DiscoveryBundleTopic != got.DiscoveryBundleTopic {
		t.Errorf("discovery_bundle_topic moved:\n golden: %s\n  built: %s",
			want.DiscoveryBundleTopic, got.DiscoveryBundleTopic)
	}
	diffTopicList(t, "command_topics", want.CommandTopics, got.CommandTopics)
	diffTopicList(t, "subscribe_filters", want.SubscribeFilters, got.SubscribeFilters)
	diffTopicList(t, "state_topics_without_entity", want.StateTopicsWithoutEntity, got.StateTopicsWithoutEntity)
}

// diffTopicList reports added and removed topics by name rather than
// dumping both lists.
func diffTopicList(t *testing.T, name string, want, got []string) {
	t.Helper()
	inWant := map[string]bool{}
	for _, s := range want {
		inWant[s] = true
	}
	inGot := map[string]bool{}
	for _, s := range got {
		inGot[s] = true
	}
	for _, s := range want {
		if !inGot[s] {
			t.Errorf("%s: topic no longer produced: %s", name, s)
		}
	}
	for _, s := range got {
		if !inWant[s] {
			t.Errorf("%s: new topic not in golden: %s", name, s)
		}
	}
}

// TestStateTopicBuildersAgree: every entity's advertised
// state_topic must be one the poll loop actually publishes to — checked
// against the real publish path, not against the golden file, so a change
// to either builder alone fails here even after a regeneration.
func TestStateTopicBuildersAgree(t *testing.T) {
	c, _, stub, catalog := realTopicCoordinator(t)

	published := map[string]bool{}
	for _, p := range publishEveryGroup(t, c, catalog, stub) {
		published[p.topic] = true
	}

	advertised := discoveryStateTopics(t, c)
	if len(advertised) != 100 {
		t.Errorf("advertised state topics = %d, want 100", len(advertised))
	}
	distinct := map[string]bool{}
	for configTopic, stateTopic := range advertised {
		distinct[stateTopic] = true
		if !published[stateTopic] {
			t.Errorf("%s advertises %s, which the poll loop never publishes to "+
				"(hass/discovery.go and coordinator/poll.go have diverged)", configTopic, stateTopic)
		}
	}
	if len(distinct) != 91 {
		t.Errorf("distinct advertised state topics = %d, want 91 (nine pairs share one)", len(distinct))
	}
}

// TestCommandTopicsAreSubscribed proves the wildcard the daemon
// subscribes to covers every command topic it advertises — the same
// class of divergence, on the inbound half.
func TestCommandTopicsAreSubscribed(t *testing.T) {
	c, _, _, _ := realTopicCoordinator(t)
	filter := "MTEC/set/+/+/+"
	if got := hass.CommandFilter("MTEC"); got != filter {
		t.Fatalf("CommandFilter = %q, want %q", got, filter)
	}
	n := 0
	for topic := range discoveryCommandTopics(c) {
		n++
		if !matchTopicFilter(filter, topic) {
			t.Errorf("%s is advertised but not covered by %s", topic, filter)
		}
	}
	if n != 11 {
		t.Errorf("command topics = %d, want 11", n)
	}
}

// TestPublishQoSAndRetain pins the delivery guarantee of every publish
// this daemon makes. Before this test, every MQTT stub in the repository
// discarded the QoS argument, so the guarantee was asserted nowhere.
//
// Every state publish is retained (a Home Assistant restart must find the
// last value) and stays at QoS 0, which has to be stated because the
// library's default is QoS 1.
func TestPublishQoSAndRetain(t *testing.T) {
	c, _, stub, catalog := realTopicCoordinator(t)

	for _, p := range publishEveryGroup(t, c, catalog, stub) {
		if p.qos != mqtt.QoS0 {
			t.Errorf("state publish %s: qos = %v, want QoS0", p.topic, p.qos)
		}
		if !p.retain {
			t.Errorf("state publish %s: retain = false, want true — a late "+
				"subscriber must get the last value, not `unknown`", p.topic)
		}
	}

	// Discovery: the one device document, retained, QoS 0, and nothing
	// else against a broker that retains no per-entity config.
	stub.mu.Lock()
	stub.publishes = nil
	stub.mu.Unlock()
	c.publishDiscovery(context.Background())
	discoveryPubs := stub.snapshotPublishes()
	if len(discoveryPubs) != 1 || discoveryPubs[0].topic != c.haBundleTopic {
		t.Fatalf("discovery publishes = %v, want the device document alone", summariseTopics(discoveryPubs))
	}
	if p := discoveryPubs[0]; p.qos != mqtt.QoS0 || !p.retain || len(p.payload) == 0 {
		t.Errorf("device document: qos %v retain %v %d bytes, want QoS0, retained, non-empty",
			p.qos, p.retain, len(p.payload))
	}
}

// TestSubscribeQoS pins the QoS of the subscriptions this daemon opens:
// the birth topic, the command plane and the maintenance commands, and the
// supersede snapshot over the discovery prefix, whose QoS is
// publisher.Config's (DiscoveryQoS).
func TestSubscribeQoS(t *testing.T) {
	c, _, stub, _ := realTopicCoordinator(t)
	if err := c.installInboundHandler(context.Background()); err != nil {
		t.Fatalf("installInboundHandler: %v", err)
	}
	c.publishDiscovery(context.Background())

	stub.mu.Lock()
	filters, qoss := append([]string(nil), stub.subscribes...), append([]mqtt.QoS(nil), stub.subscribeQoS...)
	stub.mu.Unlock()

	want := map[string]mqtt.QoS{
		"homeassistant/status": mqtt.QoS1,
		"MTEC/set/+/+/+":       mqtt.QoS1,
		// mqtt-smarthome §7 maintenance, routed by the same router.
		"MTEC/maintenance/set/#": mqtt.QoS1,
		// DiscoveryQoS — publisher.Config's QoS, which the library applies
		// to the SupersedeObserved snapshot as well as to the publishes.
		// Since go-hamqtt v0.42.0 (HQ-P1-peer-04) the snapshot window is
		// these two filters, which cover every config topic form, instead
		// of "homeassistant/#".
		"homeassistant/+/+/config":   mqtt.QoS0,
		"homeassistant/+/+/+/config": mqtt.QoS0,
	}
	if len(filters) != len(want) {
		t.Fatalf("subscribed to %v, want %d filters", filters, len(want))
	}
	for i, f := range filters {
		q, ok := want[f]
		if !ok {
			t.Errorf("unexpected subscription %s", f)
			continue
		}
		if qoss[i] != q {
			t.Errorf("subscribe %s: qos = %v, want %v", f, qoss[i], q)
		}
	}
}

// TestStatePayloadsAreCanonical pins that no state publish carries an
// empty payload. On the now-retained state plane an empty payload is
// MQTT's retraction — it deletes the stored value rather than blanking
// it, which is why retain is not just a boolean.
func TestStatePayloadsAreCanonical(t *testing.T) {
	c, _, stub, catalog := realTopicCoordinator(t)
	for _, p := range publishEveryGroup(t, c, catalog, stub) {
		if len(bytes.TrimSpace(p.payload)) == 0 {
			t.Errorf("%s published an empty payload — on the retained state plane this is a retraction", p.topic)
		}
	}
}

// TestNilValueIsNotPublished is the empty-payload contract, driven end to end
// through the production path: a nil reaching publishGroupOnce must
// produce *no publish at all* on that topic, not a retained empty payload
// that retracts the entity's last known value.
//
// The nil is injected at the reader, the only place a decode could ever
// hand one up, and flows through processValues → processOne (which
// preserves it) → formatValue (which renders "") exactly as it would in
// production. Asserting it here rather than on formatValue alone is the
// point: formatValue returning "" is correct; publishing that string is
// not.
func TestNilValueIsNotPublished(t *testing.T) {
	c, _, stub, _ := realTopicCoordinator(t)

	// grid_power carries no hass_value_items, so processOne passes the
	// value through untouched — the shortest real path from a nil read to
	// the publish call.
	const nilKey = "grid_power"
	data, ok := c.deps.Reader.(*stubReader).groupData[registers.GroupBase]
	if !ok {
		t.Fatal("no now_base group data")
	}
	if _, present := data[nilKey]; !present {
		t.Fatalf("%s is not a now_base register any more; pick another plain sensor", nilKey)
	}
	data[nilKey] = nil

	c.publishGroupOnce(t.Context(), slog.New(slog.DiscardHandler), registers.GroupBase)
	pubs := stub.snapshotPublishes()
	if len(pubs) == 0 {
		t.Fatal("no publishes — the poll path did not run")
	}

	nilTopic := hass.StateTopic("MTEC", goldenSerial, string(registers.GroupBase), nilKey)
	sawOthers := false
	for _, p := range pubs {
		if p.topic == nilTopic {
			t.Errorf("%s was published with payload %q retain=%v — an empty retained "+
				"payload retracts the entity's stored value", p.topic, p.payload, p.retain)
		}
		if len(bytes.TrimSpace(p.payload)) == 0 {
			t.Errorf("%s published an empty payload", p.topic)
		}
		if p.topic != nilTopic {
			sawOthers = true
		}
	}
	if !sawOthers {
		t.Error("the whole group was dropped, not just the nil value")
	}
}

// TestTheDeviceDocumentPreflightUsesTheClientsPacketSize pins that the
// size preflight asks the MQTT client for the PUBLISH packet's size
// (go-mqtt v1.9.0's TCPClient.PublishSize) rather than estimating it: a
// broker maximum exactly that size admits the document, one byte less
// withholds it. The client is a real, unconnected go-mqtt client —
// PublishSize needs no connection.
func TestTheDeviceDocumentPreflightUsesTheClientsPacketSize(t *testing.T) {
	c, _, _, _ := realTopicCoordinator(t)
	client := mqtt.NewTCPClient(mqtt.TCPConfig{BrokerURL: "tcp://127.0.0.1:1883"})
	c.deps.PublishSize = func(topic string, payload []byte, qos mqtt.QoS) (int, error) {
		return client.PublishSize(topic, payload, qos)
	}
	payload, err := json.Marshal(c.haBundle)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	exact, err := client.PublishSize(c.haBundleTopic, payload, mqtt.QoS0)
	if err != nil {
		t.Fatalf("PublishSize: %v", err)
	}

	c.deps.BrokerMaxPacketSize = func() (uint32, bool) { return uint32(exact), true }
	if !c.bundleFitsBroker() {
		t.Errorf("a broker maximum of exactly %d bytes withheld the %d-byte document", exact, exact)
	}
	c.deps.BrokerMaxPacketSize = func() (uint32, bool) { return uint32(exact - 1), true }
	if c.bundleFitsBroker() {
		t.Errorf("a broker maximum of %d bytes admitted the %d-byte document", exact-1, exact)
	}
}
