// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"sukramj.dev/go-hamqtt/publisher"
	"sukramj.dev/go-mqtt"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// This file covers what runs on go-hamqtt: the state plane's
// de-duplication and its delivery guarantee, the bridge availability
// announcements, and the command router. The topic tree itself is pinned
// next door, in topics_golden_test.go.

// --- step 4: the state plane ------------------------------------------------

// TestStateQoSIsStatedNotDefaulted is the single most expensive line of
// this whole step, and it is a constant.
//
// publisher.QoS's zero value is QoSUnset, which every runtime type in the
// library resolves to QoS 1. This bridge has published its entire state
// plane at QoS 0 since its first release. A StateConfig that simply
// omitted the field would therefore have tripled this bridge's broker
// traffic and changed the delivery guarantee of an installed base, inside
// a step whose stated purpose is de-duplication, with a broker capture as
// the only evidence. QoSAtMostOnce is 0x80 — outside the wire's 0-2 range
// — precisely so "unset" and "deliberately at most once" cannot be
// written the same way.
//
// The wire byte is asserted alongside the sentinel, because the sentinel
// is only useful if it resolves to 0.
func TestStateQoSIsStatedNotDefaulted(t *testing.T) {
	if StateQoS == publisher.QoSUnset {
		t.Fatal("StateQoS is the zero value, which the library reads as *unset* and resolves to QoS 1")
	}
	if StateQoS != publisher.QoSAtMostOnce {
		t.Fatalf("StateQoS = %v, want QoSAtMostOnce", StateQoS)
	}
	wire, ok := StateQoS.Wire()
	if !ok || wire != 0 {
		t.Fatalf("StateQoS.Wire() = (%d, %v), want (0, true)", wire, ok)
	}
	// The two neighbours, for the same reason: each is a separate answer
	// to a separate question and the library reads an omitted field as
	// neither.
	if w, ok := DiscoveryQoS.Wire(); !ok || w != 0 {
		t.Errorf("DiscoveryQoS.Wire() = (%d, %v), want (0, true)", w, ok)
	}
	if w, ok := CommandQoS.Wire(); !ok || w != 1 {
		t.Errorf("CommandQoS.Wire() = (%d, %v), want (1, true)", w, ok)
	}
}

// TestStatePublishIsDeduplicated is what step 4 buys. The poll loop
// re-read and re-published every value of every group on every cycle —
// roughly 11 136 messages an hour on the shipped cadences, nearly all of
// them byte-identical to the message before. A second cycle over
// unchanged values must now write nothing at all.
func TestStatePublishIsDeduplicated(t *testing.T) {
	c, _, mqttStub, _ := buildDeps(t, false)
	c.topicBase.Store(topicParts{root: "MTEC", serial: "MTEC-TEST-001"})
	log := slog.New(slog.DiscardHandler)

	c.publishGroupOnce(context.Background(), log, registers.GroupBase)
	first := len(mqttStub.snapshotPublishes())
	if first == 0 {
		t.Fatal("the first cycle published nothing")
	}

	mqttStub.mu.Lock()
	mqttStub.publishes = nil
	mqttStub.mu.Unlock()

	c.publishGroupOnce(context.Background(), log, registers.GroupBase)
	if n := len(mqttStub.snapshotPublishes()); n != 0 {
		t.Errorf("the second cycle re-published %d of %d unchanged values", n, first)
	}
}

// TestChangedStateValueIsPublished is the gate's other direction, and the
// one whose failure would be a bridge that stops reporting: a value that
// actually changed must go out.
func TestChangedStateValueIsPublished(t *testing.T) {
	c, reader, mqttStub, _ := buildDeps(t, false)
	c.topicBase.Store(topicParts{root: "MTEC", serial: "MTEC-TEST-001"})
	log := slog.New(slog.DiscardHandler)

	c.publishGroupOnce(context.Background(), log, registers.GroupBase)
	mqttStub.mu.Lock()
	mqttStub.publishes = nil
	mqttStub.mu.Unlock()

	reader.mu.Lock()
	reader.groupData[registers.GroupBase]["grid_power"] = -501
	reader.mu.Unlock()

	c.publishGroupOnce(context.Background(), log, registers.GroupBase)
	wrote := map[string]bool{}
	for _, p := range mqttStub.snapshotPublishes() {
		wrote[p.topic] = true
	}
	const base = "MTEC/status/MTEC-TEST-001/now_base/"
	if !wrote[base+"grid_power"] {
		t.Error("the changed value was suppressed by the dedup gate")
	}
	// `consumption` is a pseudo-register computed from grid_power, so it
	// legitimately changes with it. Named here rather than left as an
	// unexplained count.
	if !wrote[base+"consumption"] {
		t.Error("the pseudo-register derived from the changed value was suppressed")
	}
	if wrote[base+"inverter"] {
		t.Error("an unchanged value was re-published; the dedup gate is not engaged")
	}
	if len(wrote) != 2 {
		t.Errorf("wrote %d topics, want exactly grid_power and consumption: %v", len(wrote), wrote)
	}
}

// TestPublishOnlineRepublishesTheCachedState is the reconnect half of
// mqtt-smarthome §3.2: every status item again after a broker reconnect,
// so a broker that came back without its retained store is complete.
//
// Up to 1.x this hook only reopened the dedup gate and left the rewrite to
// the next poll, which for the hourly `static` group meant an hour without
// values. It now re-sends the cached objects itself, before any poll, and
// unchanged — original `ts` included, because the replay is the same
// observation re-delivered (openccu-loom ADR 0083).
func TestPublishOnlineRepublishesTheCachedState(t *testing.T) {
	c, _, mqttStub, _ := buildDeps(t, false)
	c.topicBase.Store(topicParts{root: "MTEC", serial: "MTEC-TEST-001"})
	log := slog.New(slog.DiscardHandler)

	c.publishGroupOnce(context.Background(), log, registers.GroupBase)
	before := map[string]string{}
	for _, p := range mqttStub.snapshotPublishes() {
		if startsWith(p.topic, "MTEC/status/") {
			before[p.topic] = string(p.payload)
		}
	}
	if len(before) == 0 {
		t.Fatal("the first cycle published no status item")
	}
	mqttStub.mu.Lock()
	mqttStub.publishes = nil
	mqttStub.mu.Unlock()

	// The broker came back; the lifecycle fires OnConnect. No poll runs.
	c.PublishOnline(context.Background())

	after := map[string]string{}
	for _, p := range mqttStub.snapshotPublishes() {
		if startsWith(p.topic, "MTEC/status/") {
			if !p.retain {
				t.Errorf("%s replayed without retain", p.topic)
			}
			after[p.topic] = string(p.payload)
		}
	}
	for topic, payload := range before {
		if after[topic] != payload {
			t.Errorf("%s: replayed %q, want the cached %q unchanged", topic, after[topic], payload)
		}
	}
	if len(after) != len(before) {
		t.Errorf("replayed %d status items, want %d", len(after), len(before))
	}
}

// --- step 5: birth and LWT --------------------------------------------------

// TestAnnouncementsUseTheBridgeTopic pins the three wire values of this
// daemon's own availability marker, `<name>/connected`, on both edges:
// 1 on a connect while the inverter is not (yet) reachable, 0 on a
// graceful stop (mqtt-smarthome 2.0 §3.1).
//
// The topic is the SAME function the discovery builder points all 100
// entities at, and it is deliberately not under the serial: the marker is
// published at CONNECT, before the STATIC read that learns the serial
// number. An availability topic no entity references is the measured
// defect of two sibling bridges — the broker dutifully writes "offline"
// on a hard crash and every entity stays available forever, showing the
// last value it ever saw.
func TestAnnouncementsUseTheBridgeTopic(t *testing.T) {
	c, _, mqttStub, _ := buildDeps(t, false)
	want := hass.ConnectedTopic(c.deps.Cfg.MQTTTopic)

	c.PublishOnline(context.Background())
	c.PublishOffline(context.Background())

	var got []publishCall
	for _, p := range mqttStub.snapshotPublishes() {
		if p.topic == want {
			got = append(got, p)
		}
	}
	if len(got) != 2 {
		t.Fatalf("announcements on %s = %d, want 2 (online then offline)", want, len(got))
	}
	if string(got[0].payload) != "1" {
		t.Errorf("birth payload = %q, want %q (broker up, inverter not known reachable)", got[0].payload, "1")
	}
	if string(got[1].payload) != "0" {
		t.Errorf("death payload = %q, want %q", got[1].payload, "0")
	}
	for i, p := range got {
		if !p.retain {
			t.Errorf("announcement %d is not retained — a marker a late subscriber cannot read tells nothing", i)
		}
		if p.qos != mqtt.QoS0 {
			t.Errorf("announcement %d: qos = %v, want QoS0 (unchanged)", i, p.qos)
		}
	}
	// And it must not be under the serial, which is the property that
	// makes publishing it at CONNECT possible at all.
	if startsWith(want, c.deps.Cfg.MQTTTopic+"/MTEC-TEST-001") {
		t.Error("the bridge status topic is scoped by the serial, which is not known at CONNECT")
	}
}

// TestWillAgreesWithTheAnnouncements closes the loop the composition root
// opens: the Last Will handed to CONNECT and the marker PublishOnline /
// PublishOffline write must be one topic and one pair of payloads. They
// are, because both come from the same publisher.Runtime.
func TestWillAgreesWithTheAnnouncements(t *testing.T) {
	c, _, mqttStub, _ := buildDeps(t, false)
	will, err := c.ha().Will()
	if err != nil {
		t.Fatalf("Will() = %v", err)
	}

	c.PublishOffline(context.Background())
	var death publishCall
	for _, p := range mqttStub.snapshotPublishes() {
		if p.topic == will.Topic {
			death = p
		}
	}
	if death.topic == "" {
		t.Fatalf("nothing was published to the will's topic %q", will.Topic)
	}
	if !bytes.Equal(death.payload, will.Payload) {
		t.Errorf("the will says %q and the graceful shutdown says %q", will.Payload, death.payload)
	}
	if mqtt.QoS(will.QoS) != death.qos || will.Retain != death.retain {
		t.Errorf("will{qos:%d retain:%v} vs announcement{qos:%v retain:%v}",
			will.QoS, will.Retain, death.qos, death.retain)
	}
	if will.Topic != hass.ConnectedTopic(c.deps.Cfg.MQTTTopic) {
		t.Errorf("will topic = %q, want the builder's %q",
			will.Topic, hass.ConnectedTopic(c.deps.Cfg.MQTTTopic))
	}
}

// --- step 5: the command router ---------------------------------------------

// routeSet hands cmd to the route's handler the way the router does:
// normalised by publisher.ParseSet (mqtt-smarthome §5.3) first.
func routeSet(t *testing.T, c *Coordinator, cmd publisher.Command) {
	t.Helper()
	v, err := publisher.ParseSet(cmd.Payload)
	if err != nil {
		t.Fatalf("ParseSet(%q): %v", cmd.Payload, err)
	}
	c.onSet(context.Background(), cmd, v)
}

// TestRoutedCommandReachesTheWriteQueue proves the router replaces the
// hand-rolled dispatch without changing what a /set publish does: the
// mqtt key is the route's third wildcard, and the write still goes
// through the bounded drop-oldest queue rather than to Modbus inline.
func TestRoutedCommandReachesTheWriteQueue(t *testing.T) {
	c, _, _, _ := buildDeps(t, false)
	c.topicBase.Store(topicParts{root: "MTEC", serial: "MTEC-TEST-001"})

	routeSet(t, c, publisher.Command{
		Topic:     "MTEC/set/MTEC-TEST-001/config/mode",
		Payload:   []byte("Eco"),
		Filter:    hass.CommandFilter("MTEC"),
		Wildcards: []string{"MTEC-TEST-001", "config", "mode"},
	})

	select {
	case req := <-c.writeQueue:
		if req.mqttKey != "mode" || req.value != "Eco" {
			t.Fatalf("queued %+v, want {mode Eco}", req)
		}
	default:
		t.Fatal("nothing was queued")
	}
}

// TestCommandForAnotherInvertersSerialIsDropped: one broker can carry
// several inverters, and a command addressed to a sibling's serial is not
// this daemon's to execute. The route's wildcard is what makes that
// checkable; the previous code compared a string prefix by hand.
func TestCommandForAnotherInvertersSerialIsDropped(t *testing.T) {
	c, _, _, _ := buildDeps(t, false)
	c.topicBase.Store(topicParts{root: "MTEC", serial: "MTEC-TEST-001"})

	routeSet(t, c, publisher.Command{
		Topic:     "MTEC/set/OTHER-INVERTER/config/mode",
		Payload:   []byte("Eco"),
		Wildcards: []string{"OTHER-INVERTER", "config", "mode"},
	})
	select {
	case req := <-c.writeQueue:
		t.Fatalf("a command for another inverter was queued: %+v", req)
	default:
	}
}

// TestCommandBeforeStaticInitIsDropped: until the STATIC read yields a
// serial there is no topic tree to validate against, and executing a
// command aimed at a tree this daemon has not claimed is worse than
// losing it.
func TestCommandBeforeStaticInitIsDropped(t *testing.T) {
	c, _, _, _ := buildDeps(t, false)
	routeSet(t, c, publisher.Command{
		Topic:     "MTEC/set/MTEC-TEST-001/config/mode",
		Payload:   []byte("Eco"),
		Wildcards: []string{"MTEC-TEST-001", "config", "mode"},
	})
	select {
	case req := <-c.writeQueue:
		t.Fatalf("a command was queued before static init: %+v", req)
	default:
	}
}

// TestRetainedCommandsAreNotDelivered pins the policy this daemon used to
// enforce with a hand-written check and now states as configuration.
//
// A retained delivery on a command topic is the broker replaying a past
// command on (re)subscribe, not a live request. Writing it to the
// inverter on every restart and reconnect would keep overriding settings
// the user has since changed — which reads from the outside like a device
// changing its own configuration.
func TestRetainedCommandsAreNotDelivered(t *testing.T) {
	c, _, mqttStub, _ := buildDeps(t, false)
	c.topicBase.Store(topicParts{root: "MTEC", serial: "MTEC-TEST-001"})
	if err := c.installInboundHandler(context.Background()); err != nil {
		t.Fatalf("installInboundHandler: %v", err)
	}
	t.Cleanup(func() { c.stopCommands(context.Background()) })

	mqttStub.deliverMsg(&mqtt.Message{
		Topic:   "MTEC/set/MTEC-TEST-001/config/mode",
		Payload: []byte("Eco"),
		Retain:  true,
	})
	c.commands.WaitIdle()

	select {
	case req := <-c.writeQueue:
		t.Fatalf("a retained command was executed: %+v", req)
	default:
	}

	// The same publish, live, must still land — otherwise this test would
	// pass on a router that delivers nothing at all.
	mqttStub.deliver("MTEC/set/MTEC-TEST-001/config/mode", []byte("Eco"))
	c.commands.WaitIdle()
	select {
	case req := <-c.writeQueue:
		if req.mqttKey != "mode" {
			t.Fatalf("queued %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("a live command was not routed")
	}
}

// TestCheckDisjointRefusesASelfEcho is the guard this daemon had no
// equivalent of. It is asserted by making it fire: a command route that
// covers a topic this daemon publishes must fail the boot, because a
// self-echo turns a state publish into a command and the least
// diagnosable shape of that is a device that appears to change its own
// settings.
func TestCheckDisjointRefusesASelfEcho(t *testing.T) {
	c, _, _, _ := buildDeps(t, false)
	c.serialNo = "MTEC-TEST-001"

	// The real wiring is disjoint.
	if err := c.checkCommandDisjoint(); err != nil {
		t.Fatalf("the shipped wiring is not disjoint: %v", err)
	}

	// A route that swallows the whole publish root is not.
	if err := c.commands.Handle(c.deps.Cfg.MQTTTopic+"/#", func(context.Context, publisher.Command) {}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if err := c.checkCommandDisjoint(); err == nil {
		t.Fatal("a route covering every state topic this daemon publishes was accepted")
	}
}

// TestCommandRouteAndFilterAreOneString: the subscription, the route and
// publisher.StateConfig.CommandFilters all read hass.CommandFilter. Three
// literals is how the guard and the thing it guards drift apart.
func TestCommandRouteAndFilterAreOneString(t *testing.T) {
	c, _, mqttStub, _ := buildDeps(t, false)
	if err := c.installInboundHandler(context.Background()); err != nil {
		t.Fatalf("installInboundHandler: %v", err)
	}
	t.Cleanup(func() { c.stopCommands(context.Background()) })

	want := hass.CommandFilter(c.deps.Cfg.MQTTTopic)
	maintenance := hass.NewLayout(c.deps.Cfg.MQTTTopic).Maintenance("set") + "/#"
	filters := c.commands.Filters()
	if !slices.Equal(filters, []string{maintenance, want}) && !slices.Equal(filters, []string{want, maintenance}) {
		t.Fatalf("router filters = %v, want [%q %q]", filters, want, maintenance)
	}
	if mqttStub.countSubscribes(want) != 1 {
		t.Errorf("the router did not subscribe %q", want)
	}
}

// TestEmptyStatePayloadIsRefusedByBothLayers records why the poll loop's
// own empty-payload guard is now belt AND braces, and asserts the
// braces.
//
// On the retained state plane an empty payload is MQTT's retraction: it
// deletes the entity's stored value rather than blanking it. The guard in
// publishGroupOnce predates this step and still earns its place — it
// names the offending topic in a warning, which an error return does not.
// But it is no longer the only thing standing there: the library refuses
// an empty retained state publish outright, with a sentinel that says to
// use Evict if a retraction was actually meant.
//
// This is stated explicitly because removing the poll loop's guard is a
// mutation the suite does NOT catch — and that is correct rather than a
// gap, since the wire outcome is identical either way. What would not be
// identical is the diagnosis, so both layers are kept and this test pins
// the one that is new.
func TestEmptyStatePayloadIsRefusedByBothLayers(t *testing.T) {
	c, _, mqttStub, _ := buildDeps(t, false)

	_, err := c.deps.StatePlane.Publish(t.Context(), "MTEC/MTEC-TEST-001/now-base/x/state", nil)
	if !errors.Is(err, publisher.ErrEmptyStatePayload) {
		t.Fatalf("err = %v, want ErrEmptyStatePayload — an empty retained payload would "+
			"otherwise delete the entity's last known value", err)
	}
	if n := len(mqttStub.snapshotPublishes()); n != 0 {
		t.Errorf("the refused publish still put %d messages on the wire", n)
	}
}

// TestPublishOnlineReopensTheDiscoveryGate is the half of the reconnect
// path the step-5 hook left out, and it is a regression against 1.9.x.
//
// A (re)connect may be to a broker that came back without its retained
// store — a mosquitto restarted without persistence, a broker failover, a
// cloud broker's session reset. The state plane already handled it
// (TestPublishOnlineReopensTheDedupGate); the discovery plane did not. Two
// gates held the document shut: discoverySent, which nothing cleared
// except a Home Assistant birth, and publisher.Runtime's `declared` map,
// which still held the document's bytes for a broker that no longer had
// them. Measured before the fix: republished 0 times, discoverySent true.
//
// Home Assistant would then show no entities for this device until the
// DAEMON was restarted, with nothing in either log.
//
// resetHAPlane plus the discoverySent clear is the fix, and both halves are
// asserted: the republisher must be armed, and the write must actually go
// out when it fires.
func TestPublishOnlineReopensTheDiscoveryGate(t *testing.T) {
	c, _, mqttStub, _ := buildDeps(t, true)
	c.deps.Logger = slog.New(slog.DiscardHandler)
	initDiscovery(t, c)

	const doc = "homeassistant/device/mtec-test-001/config"
	c.publishDiscovery(context.Background())
	if !c.discoverySent.Load() {
		t.Fatal("the first publish did not mark discovery sent; the fixture is wrong")
	}
	mqttStub.mu.Lock()
	mqttStub.publishes = nil
	mqttStub.mu.Unlock()

	// The broker came back — without its retained store. The lifecycle
	// fires OnConnect.
	c.PublishOnline(context.Background())
	if c.discoverySent.Load() {
		t.Error("discovery is still marked sent after a reconnect; discoveryRepublisher " +
			"never fires and the device is never re-announced")
	}

	// And the republish actually writes, rather than being deduped away by
	// a runtime that remembers a broker's forgotten retained store.
	c.publishDiscovery(context.Background())
	var wrote int
	for _, p := range mqttStub.snapshotPublishes() {
		if p.topic == doc && len(p.payload) > 0 {
			wrote++
		}
	}
	if wrote != 1 {
		t.Errorf("the device document was written %d times after the reconnect, want 1", wrote)
	}
}

// TestTheBirthSubscriptionIsHomeAssistantsOwnBirthTopic closes a defect
// that is silent in both logs and that no fixture could reach, because
// every one of them hardcodes "homeassistant".
//
// HASS_BASE_TOPIC is a prefix and every consumer appends to it. This
// daemon built its birth subscription by concatenation
// ("<base>/status") while go-hamqtt's publisher.BirthTopic — exported for
// exactly this and used nowhere in the repository — trims a trailing
// slash. A base written "homeassistant/" therefore had the daemon
// subscribe "homeassistant//status" while Home Assistant announces on
// "homeassistant/status": an empty topic level is legal and DISTINCT, so
// the two never meet.
//
// The bundle still landed, because the library trimmed where the
// coordinator did not — which is why nothing surfaced it. The consequence
// is that after EVERY Home Assistant restart the entities were gone until
// the daemon itself was restarted: discoverySent is only cleared by a
// birth that never arrived.
//
// Closed twice over: the value is normalised at the config boundary, and
// the topic is the library's rather than a second spelling.
//
// Since go-hamqtt v0.42.0 (decision 72, api-145) the library's answer is
// [publisher.Runtime.BirthTopic], and it is `homeassistant/status`
// whatever the prefix: Home Assistant derives its default birth topic
// from the constant default prefix, not from the configured discovery
// prefix, so `<base>/status` under a non-default base never heard the
// default birth.
func TestTheBirthSubscriptionIsHomeAssistantsOwnBirthTopic(t *testing.T) {
	for _, base := range []string{"homeassistant", "homeassistant/", "ha/disc/", "ha/disc"} {
		cfg := buildConfig(t, true)
		// The RAW value, deliberately: config.NormalizeHASSBaseTopic already
		// trims it at the loader, and a test that fed the trimmed value in
		// would pin only that lock. This one pins the second — that the
		// coordinator reads the runtime's birth topic rather than spelling
		// the topic itself — so removing either is a failing test.
		cfg.HASSBaseTopic = base

		mqttStub := newStubMQTT()
		deps := Deps{
			Cfg:     cfg,
			Catalog: &registers.Map{},
			Modbus:  &stubModbus{},
			Reader:  newStubReader(),
			MQTT:    mqttStub,
			Logger:  slog.New(slog.DiscardHandler),
		}
		wirePlanes(t, &deps, mqttStub)
		c := New(deps)

		// What Home Assistant publishes by default, whatever the prefix.
		const want = "homeassistant/status"
		if c.hassStatusTopic != want {
			t.Errorf("HASS_BASE_TOPIC %q: subscribes %q, Home Assistant publishes %q — "+
				"the birth never arrives and the entities stay gone after every HA restart",
				base, c.hassStatusTopic, want)
		}
		if got := c.ha().BirthTopic(); c.hassStatusTopic != got {
			t.Errorf("HASS_BASE_TOPIC %q: %q is a second spelling of Runtime.BirthTopic() = %q",
				base, c.hassStatusTopic, got)
		}
		// And the loader trims it too, so neither lock is load-bearing alone.
		if got := config.NormalizeHASSBaseTopic(base); got != strings.TrimRight(base, "/") {
			t.Errorf("config.NormalizeHASSBaseTopic(%q) = %q", base, got)
		}
	}
}

// TestTheBirthSubscriptionFollowsHASSBirthTopic: with HASS_BIRTH_TOPIC set
// the runtime's BirthTopic is the configured topic, and the subscription
// the inbound handler opens is that topic — the option flows through the
// runtime, not a second spelling.
func TestTheBirthSubscriptionFollowsHASSBirthTopic(t *testing.T) {
	const birth = "ha/disc/status"
	cfg := buildConfig(t, true)
	cfg.HASSBaseTopic = "ha/disc"
	cfg.HASSBirthTopic = birth

	mqttStub := newStubMQTT()
	deps := Deps{
		Cfg:     cfg,
		Catalog: &registers.Map{},
		Modbus:  &stubModbus{},
		Reader:  newStubReader(),
		MQTT:    mqttStub,
		Logger:  slog.New(slog.DiscardHandler),
	}
	wirePlanes(t, &deps, mqttStub)
	c := New(deps)
	if got := c.ha().BirthTopic(); got != birth {
		t.Fatalf("Runtime.BirthTopic() = %q, want the configured %q", got, birth)
	}
	if err := c.installInboundHandler(t.Context()); err != nil {
		t.Fatalf("installInboundHandler: %v", err)
	}
	t.Cleanup(func() { c.stopCommands(context.Background()) })
	if got := mqttStub.countSubscribes(birth); got != 1 {
		t.Errorf("subscribed %s %d times, want 1 (subscriptions: %v)", birth, got, mqttStub.subscribes)
	}
}
