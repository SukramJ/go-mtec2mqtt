// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

// Package coordinator orchestrates the M-TEC → MQTT data flow.
//
// One coordinator instance owns the Modbus transport, the MQTT
// transport, and (optionally) the Home Assistant integration. Run
// launches a fan-out of long-running goroutines — one per register
// group's polling cadence, plus a watchdog and a writer that drains
// inbound HA commands — and blocks until its context is cancelled or
// a child goroutine returns an error.
//
// All I/O lives in the wired-in transports; the coordinator itself
// only sequences calls and turns register values into MQTT payloads.
package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"sukramj.dev/go-hamqtt/discovery"
	"sukramj.dev/go-hamqtt/publisher"
	hagomqtt "sukramj.dev/go-hamqtt/publisher/gomqtt"
	"sukramj.dev/go-mqtt"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/diag"
	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
	"github.com/SukramJ/go-mtec2mqtt/internal/state"
	"github.com/SukramJ/go-mtec2mqtt/internal/version"
)

// Errors surfaced to synchronous (web UI) writers whose command never
// reached the inverter. The MQTT command path only logs them.
var (
	// ErrWriteQueueFull means the write queue stayed full even after
	// making room, so the command was not accepted.
	ErrWriteQueueFull = errors.New("coordinator: write queue full")
	// ErrWriteSuperseded means the queued command was dropped to make
	// room for a newer one — the newer command is the one that runs.
	ErrWriteSuperseded = errors.New("coordinator: write superseded by a newer command")
	// ErrWriteTooOld means the command waited longer than commandMaxAge.
	ErrWriteTooOld = errors.New("coordinator: the command waited too long for the inverter")
	// errWriteAbandoned ends a command whose caller was already told that it
	// failed.
	errWriteAbandoned = errors.New("coordinator: the caller is gone")
)

// ModbusClient is the subset of [*modbus.Client] the coordinator needs
// for its watchdog. Defined narrow so tests can stub it without
// dragging the whole TCP machinery in.
type ModbusClient interface {
	Connect(ctx context.Context) error
	Close() error
	IsConnected() bool
}

// MQTTPublisher is the subset of [*mqtt.TCPClient] the coordinator
// publishes through. Matches the interface in the go-mqtt module verbatim
// so the real client satisfies it for free.
type MQTTPublisher interface {
	Publish(ctx context.Context, topic string, payload []byte, qos mqtt.QoS, retain bool, opts ...mqtt.PublishOption) error
}

// MQTTSubscriber is the subset of [*mqtt.TCPClient] used to receive
// inbound HA command messages.
type MQTTSubscriber interface {
	Subscribe(ctx context.Context, filter string, qos mqtt.QoS, handler mqtt.MessageHandler, opts ...mqtt.SubscribeOption) (mqtt.SubscribeResult, error)
	Unsubscribe(ctx context.Context, filter string) error
}

// Reader is the subset of [*modbus.Reader] the coordinator pulls
// register data through.
type Reader interface {
	ReadGroup(ctx context.Context, g registers.Group) (map[string]any, error)
	ReadRegister(ctx context.Context, key string) (any, error)
	WriteRegisterByMQTT(ctx context.Context, mqttKey, value string) error
	WriteRawByMQTT(ctx context.Context, mqttKey string, raw uint16) error
}

// Deps bundles the wired-in collaborators. Keeping them in a struct
// (rather than a long [New] parameter list) makes test setup
// readable and lets callers swap a single dependency at a time.
type Deps struct {
	Cfg     *config.Config
	Catalog *registers.Map
	Modbus  ModbusClient
	Reader  Reader
	MQTT    interface {
		MQTTPublisher
		MQTTSubscriber
	}
	HASS   *hass.Discovery // nil when HASS_ENABLE=false
	Logger *slog.Logger    // nil → slog.Default()
	// Now returns the wall-clock time used for api_date. Defaults to
	// time.Now; tests inject a fixed clock.
	Now func() time.Time
	// Store, when non-nil, receives a copy of every published group so
	// the optional web UI can render live values. Nil disables caching
	// (the pure-MQTT default path).
	Store *state.Store
	// Virtual lists synthetic switch entities the coordinator implements
	// (charge/discharge "active"). Their on/off state is derived from the
	// target register on every poll and their writes toggle that register
	// between the configured value and 0. Empty disables the feature.
	Virtual []hass.VirtualSwitch
	// DataDir is the directory the battery mode of the evcc profile
	// (evcc_store.go) and what is remembered about the inverter
	// (inverter_store.go) are kept in across a restart. Empty keeps both in
	// memory.
	DataDir string

	// BrokerUp is closed once the first connection to the broker stands; the
	// subscriptions wait for it, nothing else does. nil means it stands.
	BrokerUp <-chan struct{}
	// BrokerConnected reports the broker connection for the web UI; nil
	// shows it as up.
	BrokerConnected func() bool

	// NewHARuntime builds this daemon's Home Assistant plane: the retained
	// device document it publishes and the bridge availability marker its
	// Last Will clears. Required.
	//
	// It is a FACTORY rather than an instance, so a runtime never outlives
	// the broker connection it describes. See [Coordinator.resetHAPlane].
	//
	// It is built at the composition root rather than here for a reason
	// that cannot be worked around: [publisher.Runtime.Will] has to be read
	// BEFORE the MQTT client is constructed, because the Last Will is part
	// of CONNECT. Having the runtime state the will is what makes the topic
	// the broker writes 0 to and the topic every one of the 100
	// entities names as its availability source provably one string — with
	// a will no entity references, a hard crash leaves every entity
	// available forever, showing the last value it ever saw. Every runtime the factory returns
	// answers Will() identically, because the answer is derived from the
	// [publisher.Config] and from nothing else.
	NewHARuntime func() *publisher.Runtime

	// BrokerMaxPacketSize reports the largest packet the broker said it
	// would accept (the MQTT 5.0 CONNACK Maximum Packet Size property),
	// and whether that is known at all. Optional: a nil hook, or a false
	// second return, disables the preflight in [Coordinator.publishDiscovery]
	// and restores the pre-fix behaviour of finding out by publishing.
	//
	// It is a hook rather than a value because the answer is renegotiated
	// on every CONNECT, and a hook rather than a widened MQTT interface
	// because ConnectResult belongs to the concrete client, which this
	// package deliberately does not name.
	BrokerMaxPacketSize func() (uint32, bool)

	// PublishSize reports the size in bytes of the PUBLISH packet the
	// client would put on the wire for this topic, payload and QoS — the
	// MQTT client's own count (go-mqtt's TCPClient.PublishSize, v1.9.0),
	// fixed header and protocol-version properties included. Optional
	// like BrokerMaxPacketSize: a nil hook disables the preflight in
	// [Coordinator.publishDiscovery].
	PublishSize func(topic string, payload []byte, qos mqtt.QoS) (int, error)

	// StatePlane writes every register's retained state value. Required.
	//
	// Built at the composition root for the same reason as HARuntime and
	// for one of its own: the one thing it must be told is the quality of
	// service, and that is a statement about an installed base rather than
	// about this package. See [StateQoS].
	StatePlane *publisher.StatePublisher

	// Instance publishes `<name>/info` on every broker connect and serves
	// the mqtt-smarthome maintenance topics through this coordinator's
	// command router. Optional: nil publishes no info and routes no
	// maintenance command.
	Instance *publisher.Instance

	// Reports receives the diagnostic reports of the Modbus link, the
	// polls and the commands; nil records none.
	Reports *diagreport.Store
	// Startup is the start report: the coordinator adds the Modbus
	// connect and the STATIC read and finishes it. Nil records nothing.
	Startup *diag.Startup
	// Traffic is the Modbus client's request log, for the reports'
	// messages. Optional.
	Traffic *diag.Traffic
	// Identifiers are the configuration's identifying values (the
	// inverter's address, the broker, the accounts) every report names
	// for its public variant.
	Identifiers []string
	// Probe runs the unit-id probe when the STATIC read finds no answer
	// under MODBUS_SLAVE; nil runs none. See [Coordinator.unitProbe].
	Probe func(context.Context) diagreport.Finding
}

// StateQoS is the delivery guarantee of every state publish this daemon
// makes, stated rather than defaulted.
//
// QoS 0 (poll.go's publish call, pinned by TestPublishQoSAndRetain): changing
// the delivery guarantee of an installed base on the wire is its own release.
//
// It has to be SAID, and that is the trap this constant exists to close.
// [publisher.QoS]'s zero value is QoSUnset, which resolves to QoS 1 —
// so a StateConfig that simply omitted the field would silently have put
// every state publish at QoS 1, a PUBACK for each.
// [publisher.QoSAtMostOnce] is deliberately 0x80, outside the wire's 0-2
// range, precisely so "unset" and "deliberately at most once" cannot be
// written the same way.
//
// Changing it is its own release with its own changelog line.
const StateQoS = publisher.QoSAtMostOnce

// CommandQoS is the delivery guarantee of this daemon's command
// subscription, likewise stated.
//
// QoS 1, unchanged and pinned by TestSubscribeQoS: a command dropped in
// transit is a button press in Home Assistant that did nothing, with
// nothing anywhere to explain it. It is spelled out beside [StateQoS]
// because the two are different answers to different questions and the
// library reads an omitted field as neither.
const CommandQoS = publisher.QoSAtLeastOnce

// HARuntimeConfig is the publisher.Config this daemon's Home Assistant
// plane runs on, in ONE place: the composition root and the test fixtures
// both build their runtimes from it, so a test cannot exercise a runtime
// production does not have.
func HARuntimeConfig(cfg *config.Config, logger *slog.Logger) publisher.Config {
	return publisher.Config{
		Prefix: cfg.HASSBaseTopic,
		// Empty is go-hamqtt's default, homeassistant/status: Home
		// Assistant's default birth topic whatever the discovery prefix.
		// HASS_BIRTH_TOPIC only when the operator
		// changed it in the MQTT integration. The coordinator's birth
		// subscription reads it back through Runtime.BirthTopic.
		BirthTopic: cfg.HASSBirthTopic,
		// mqtt-smarthome 2.0: the Last Will writes 0 on `<name>/connected`,
		// AnnounceOnline the level SetConnected last set.
		Layout: hass.NewLayout(cfg.MQTTTopic),
		QoS:    DiscoveryQoS,
		// A superseded per-entity config is retracted only where the broker
		// still retains one, so a connect costs no empty retractions (each
		// of which Home Assistant would log as a conflicting discovery
		// message). The migration from per-entity configs ran in 2.x.
		SupersedeObserved: true,
		// Home Assistant refuses a device document whole only over its
		// device/origin blocks and a component's platform/unique_id; any
		// other bad component costs that one entity. Containment withholds
		// exactly those components instead of the whole document.
		Contain: &discovery.ContainOptions{},
		Logger:  logger,
	}
}

// DiscoveryQoS is the delivery guarantee of every retained discovery
// config publish and of the bridge availability marker.
//
// QoS 0, unchanged and pinned by TestPublishQoSAndRetain. It is the
// library's [publisher.Config] QoS, which also governs the sweep's
// snapshot subscription — the reason that window subscribes at QoS 0
// where this daemon's hand-rolled reconcile did the same.
const DiscoveryQoS = publisher.QoSAtMostOnce

// Coordinator is the M-TEC → MQTT data-flow root.
type Coordinator struct {
	deps Deps

	// ident is what the last STATIC read said about the inverter, nil before
	// the first one. topicBase is set with the first and keeps its serial:
	// another one ends Run (ErrInverterReplaced).
	ident     atomic.Pointer[identity]
	topicBase atomic.Value // topicParts

	// answering is set while the inverter answers: since a value was read on
	// this connection, until a whole round of reads brings none. An open
	// socket alone says little: a gateway accepts connections for an inverter
	// that hangs or boots.
	answering atomic.Bool
	// silent counts the base reads without a value since any group last
	// brought one; see noteAnswer.
	silent atomic.Int32
	// confirmed is set once the inverter on this connection has named the
	// serial number the topics are keyed on. Nothing is read for publishing
	// and nothing is written before.
	confirmed atomic.Bool
	// linkMu is held for reading from the look at confirmed until the write is
	// answered. No new connection is made meanwhile: a write that waits behind a
	// poll would otherwise go to whatever inverter answers there.
	linkMu sync.RWMutex
	// linkGen counts the connections, so that what was read on an earlier one
	// is not taken for the state on this one.
	linkGen atomic.Uint64
	// linkWake makes the watchdog look at once.
	linkWake chan struct{}
	// relinked holds the channel that is closed when a new connection is
	// confirmed; every poll loop then reads at once.
	relinked atomic.Pointer[chan struct{}]
	// replaced carries ErrInverterReplaced from a poll to the watchdog, which
	// ends Run with it.
	replaced chan error
	// reporting counts the command reports being finished in the background.
	reporting sync.WaitGroup

	// memory is what is remembered about the inverter across restarts.
	memory inverterMemory

	// startedAt stamps construction so the web health view can report
	// uptime. Set from Deps.Now in New.
	startedAt time.Time

	secondaryIdx  atomic.Int32
	discoverySent atomic.Bool

	// haRuntime is the Home Assistant plane for the CURRENT broker
	// connection. Swapped wholesale on every (re)connect by
	// [Coordinator.resetHAPlane]; read through [Coordinator.ha].
	haRuntime atomic.Pointer[publisher.Runtime]

	// haBundle is the one retained device document this daemon publishes,
	// rendered once after the STATIC read that supplies the serial the
	// node id and the device block are keyed on. Nil means the document
	// could not be built or did not validate, and publishDiscovery then
	// publishes NOTHING — see buildBundle.
	haBundle *discovery.Bundle
	// haBundleTopic caches haBundle's config topic.
	haBundleTopic string
	// discoveryGen counts Home Assistant birth announcements.
	// publishDiscovery samples it before its first publish and only marks
	// discovery as sent when it is unchanged afterwards, so a birth that
	// arrives mid-publish is not swallowed by the final Store(true).
	discoveryGen atomic.Uint64
	// birthSeen asks the discovery loop to send the document again; discWake
	// makes it look at once.
	birthSeen  atomic.Bool
	discWake   chan struct{}
	writeQueue chan writeReq
	// writeWorkerUp reports whether writeWorker is draining the queue.
	// The synchronous web write path waits for a queued command's reply,
	// which only ever arrives while the worker runs — before Run (or
	// after it returned) that path dispatches inline instead of blocking
	// on a queue nobody reads.
	writeWorkerUp atomic.Bool

	// hassStatusTopic caches the topic Home Assistant announces its
	// birth on — the runtime's [publisher.Runtime.BirthTopic],
	// `homeassistant/status` whatever HASS_BASE_TOPIC is, unless
	// HASS_BIRTH_TOPIC names another — so the message handler can compare
	// topic strings without rebuilding it on every inbound publish.
	hassStatusTopic string

	// virtualByKey indexes the synthetic switches by their MQTT key for
	// write routing. lastActive remembers the last non-zero value seen on
	// each target register so a switch can restore it when toggled on;
	// guarded by lastActiveMu.
	virtualByKey map[string]hass.VirtualSwitch
	lastActiveMu sync.Mutex
	lastActive   map[string]float64

	// unmappedSeen is the set of (register, value) pairs already logged as
	// unmapped, so a code the catalog does not map is reported once rather
	// than on every poll. Guarded by unmappedMu; lazily allocated and
	// bounded by maxUnmappedLogged. See [Coordinator.noteUnmapped].
	unmappedMu   sync.Mutex
	unmappedSeen map[string]struct{}

	// commands routes inbound /set publishes. It is built here rather than
	// at the composition root because the handler it dispatches to is a
	// method of this type; what the composition root would otherwise own —
	// the QoS — is stated once, in [CommandQoS].
	commands *publisher.CommandRouter

	// evcc is the battery mode commanded through the evcc profile.
	evcc evccState

	// diag is the coordinator's part of the diagnostic reports (diag.go).
	diag diagState
}

// writeReq is one HA → device command pending dispatch.
type writeReq struct {
	mqttKey string
	value   string
	// topic and payload are the `set` request as it arrived, for the warn
	// line a rejected or failed request gets (mqtt-smarthome §3.3). Empty
	// for a web UI write.
	topic   string
	payload string
	// reply, when non-nil, receives the dispatch outcome exactly once so
	// a synchronous caller (the web UI) can return it. Must be buffered
	// (capacity 1) — the worker never blocks on a caller that gave up.
	reply chan error
	// retry marks the bridge's own repeat of a command that failed before:
	// a failure is logged, but cuts no further command report.
	retry bool
	// at is when the command was accepted; see commandMaxAge.
	at time.Time
	// gone is closed when a synchronous caller stops waiting.
	gone <-chan struct{}
}

// replyTo delivers a result to a synchronous caller, if there is one.
// Non-blocking: the buffer holds the single value a caller can consume,
// and a caller whose context expired is simply gone.
func replyTo(req writeReq, err error) {
	if req.reply == nil {
		return
	}
	select {
	case req.reply <- err:
	default:
	}
}

// New constructs a Coordinator. It does not touch the network or
// spawn goroutines — call [Coordinator.Run] for that.
func New(d Deps) *Coordinator {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	vbk := make(map[string]hass.VirtualSwitch, len(d.Virtual))
	for _, v := range d.Virtual {
		vbk[v.Key] = v
	}
	if d.NewHARuntime == nil {
		panic("coordinator: Deps.NewHARuntime is required; build it at the composition root so Will() can be read before CONNECT")
	}
	runtime := d.NewHARuntime()
	if runtime == nil {
		panic("coordinator: Deps.NewHARuntime returned nil")
	}
	if d.StatePlane == nil {
		panic("coordinator: Deps.StatePlane is required; build it at the composition root so the state QoS is stated there")
	}
	c := &Coordinator{
		deps:            d,
		startedAt:       d.Now(),
		writeQueue:      make(chan writeReq, 32),
		hassStatusTopic: runtime.BirthTopic(),
		virtualByKey:    vbk,
		lastActive:      make(map[string]float64),
		linkWake:        make(chan struct{}, 1),
		replaced:        make(chan error, 1),
		discWake:        make(chan struct{}, 1),
	}
	c.armRelinked()
	c.haRuntime.Store(runtime)
	c.initDiag()
	// The router subscribes and dispatches; it never publishes, so it goes
	// straight to the client rather than through whatever breaker the
	// composition root put in front of the publish half. Breaking the
	// subscribe path would only delay resubscription after a reconnect.
	c.commands = publisher.NewCommandRouter(hagomqtt.Split(d.MQTT, d.MQTT), publisher.CommandConfig{
		QoS: CommandQoS,
		// One route, one worker: this daemon serialises every write behind
		// its own drop-oldest queue anyway (see enqueueWrite), and the
		// Modbus client serialises the wire transactions behind that, so a
		// second worker would only deepen a queue without speeding the
		// inverter up.
		Workers: 1,
		// Unchanged, and the default is the behaviour this daemon already
		// had by hand: a retained delivery on a command topic is the broker
		// replaying a past command on (re)subscribe, not a live request.
		// Writing it to the inverter on every restart and reconnect would
		// keep overriding settings the user has since changed. Home
		// Assistant never publishes commands retained, so dropping them
		// loses nothing.
		DeliverRetained: false,
		// The handlers only queue, so there is nothing to wait for long.
		StopDrain: time.Second,
		Logger:    d.Logger,
	})
	return c
}

// Run executes the daemon loop until ctx is cancelled:
//
//  1. subscribe the command topics and, with HA discovery enabled, Home
//     Assistant's birth topic, beside everything else, so that neither the
//     broker nor the inverter waits for the other;
//  2. connect the inverter, retried with bounded backoff: at boot a wrong IP
//     and a gateway that is still coming up look identical;
//  3. read the STATIC register group for the serial number every topic is
//     keyed on;
//  4. run the polls, the write worker, the watchdog, the evcc loop and the
//     discovery loop, which first waits HASS_BIRTH_GRACETIME.
//
// It returns [ErrInverterReplaced] when another inverter answers.
func (c *Coordinator) Run(ctx context.Context) error {
	log := c.deps.Logger

	log.Info("coordinator.starting",
		slog.String("modbus", c.deps.Cfg.ModbusIP),
		slog.String("mqtt", c.deps.Cfg.MQTTServer),
		slog.Bool("hass", c.deps.Cfg.HASSEnable))

	if err := c.routeCommands(); err != nil {
		return err
	}
	defer func() { _ = c.deps.Modbus.Close() }()
	g, runCtx := errgroup.WithContext(ctx)
	if c.deps.HASS != nil {
		g.Go(func() error {
			c.waitForBroker(runCtx)
			_ = c.subscribeBirth(runCtx)
			return nil
		})
	}
	g.Go(func() error {
		c.waitForBroker(runCtx)
		_ = c.subscribeCommands(runCtx)
		return nil
	})
	g.Go(func() error { return c.serve(runCtx, g) })
	err := g.Wait()

	// Stop the command plane before the availability marker goes to
	// "offline": a command accepted after this daemon has announced itself
	// gone would be executed by nobody and acknowledged by nothing.
	stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer stopCancel()
	c.stopCommands(stopCtx)
	c.waitReports(stopCtx)

	// Context cancellation is the expected exit, not a failure.
	if err != nil && ctx.Err() == nil {
		return err
	}
	log.Info("coordinator.stopped")
	return nil
}

// serve brings the inverter up and then starts the loops in g.
func (c *Coordinator) serve(ctx context.Context, g *errgroup.Group) error {
	if err := c.connectModbus(ctx); err != nil {
		return err
	}
	if err := c.waitForStatic(ctx); err != nil {
		return err
	}
	// The self-echo guard, now that every state topic's serial is known.
	if err := c.checkCommandDisjoint(); err != nil {
		return err
	}
	c.noteConfirmed(ctx)
	c.clearSwitchedOff(ctx)
	c.retireFormer(ctx)
	evccActive := c.startEVCC(ctx)

	c.spawnPolls(ctx, g)
	g.Go(func() error { return c.writeWorker(ctx) })
	g.Go(func() error { return c.modbusWatchdog(ctx) })
	if evccActive {
		g.Go(func() error { return c.evccLoop(ctx) })
	}
	if c.deps.HASS != nil {
		g.Go(func() error { return c.discoveryLoop(ctx) })
	}
	c.replayEarlyEVCC(ctx)
	return nil
}

// waitForBroker waits for the first connection, so that the subscriptions
// follow it at once instead of after a grown pause.
func (c *Coordinator) waitForBroker(ctx context.Context) {
	if c.deps.BrokerUp == nil {
		return
	}
	select {
	case <-ctx.Done():
	case <-c.deps.BrokerUp:
	}
}

// waitReports waits for the reports being finished, until ctx ends.
func (c *Coordinator) waitReports(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		c.reporting.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// clearSwitchedOff clears the retained topics of the evcc profile while it is
// off: evcc would go on reading its last values as live.
func (c *Coordinator) clearSwitchedOff(ctx context.Context) {
	tp, ok := c.loadTopicParts()
	if !ok || c.deps.Cfg.EVCCEnable {
		return
	}
	// What does not get through is made up by the next Republish.
	if err := c.deps.StatePlane.Evict(ctx, evccTopics(tp)...); err != nil {
		c.deps.Logger.Warn("coordinator.evict_failed", slog.String("err", err.Error()))
	}
}

// subscribeBirth subscribes Home Assistant's birth topic (Runtime.BirthTopic).
// Like subscribeCommands it is retried until ctx ends: a broker that is still
// booting looks exactly like one that will never accept the filter, and what
// it costs is only what the subscription is for.
func (c *Coordinator) subscribeBirth(ctx context.Context) error {
	return c.retryWithBackoff(ctx, "coordinator.subscribe_retry",
		func(ctx context.Context) error {
			_, err := c.deps.MQTT.Subscribe(ctx, c.hassStatusTopic, mqtt.QoS1, c.onMessage)
			return err
		},
		slog.String("filter", c.hassStatusTopic))
}

// subscribeCommands subscribes what routeCommands routed.
func (c *Coordinator) subscribeCommands(ctx context.Context) error {
	return c.retryWithBackoff(ctx, "coordinator.subscribe_retry", c.commands.Start,
		slog.String("filter", hass.CommandFilter(c.deps.Cfg.MQTTTopic)))
}

// routeCommands routes every writable entity's `set` topic and the
// maintenance commands through [publisher.CommandRouter].
//
// Narrow filters rather than one fat '#' wildcard, so an unrelated topic
// on the broker cannot drive the daemon:
//
//	<name>/set/+/+/+         → the command plane
//	<name>/maintenance/set/# → the mqtt-smarthome maintenance commands
//
// The route's '+' levels arrive already split
// ([publisher.Command.Wildcards]), handlers run on a router worker rather than
// the transport's read loop, retained commands are dropped by policy, and the
// subscription carries MQTT 5.0's No Local so this process cannot echo its own
// publishes back into its own handler.
//
// A rejected route is a programming error (a malformed filter, a duplicate, or
// an overlap with another route), not a broker condition.
func (c *Coordinator) routeCommands() error {
	filter := hass.CommandFilter(c.deps.Cfg.MQTTTopic)
	// HandleSet rather than Handle: the payload arrives normalised per
	// mqtt-smarthome §5.3 — `{"val": x}` as x, an empty payload dropped,
	// malformed JSON logged at warn with topic and payload.
	if err := c.commands.HandleSet(filter, c.onSet); err != nil {
		return fmt.Errorf("coordinator: route %s: %w", filter, err)
	}
	// The evcc profile's commands, one level deeper than the register
	// commands, so the two routes cannot overlap.
	if c.deps.Cfg.EVCCEnable {
		evccFilter := hass.EVCCCommandFilter(c.deps.Cfg.MQTTTopic)
		if err := c.commands.HandleSet(evccFilter, c.onEVCCSet); err != nil {
			return fmt.Errorf("coordinator: route %s: %w", evccFilter, err)
		}
	}
	// `<name>/maintenance/set/#` on the same router, so the maintenance
	// commands share its QoS, its retained drop and its worker. Registers
	// nothing when MQTT_MAINTENANCE is off.
	if c.deps.Instance != nil {
		if err := c.deps.Instance.Register(c.commands); err != nil {
			return fmt.Errorf("coordinator: route maintenance: %w", err)
		}
	}
	return nil
}

// checkCommandDisjoint refuses a boot in which anything this daemon
// publishes would land inside its own command subscription and be echoed
// straight back into [Coordinator.onSet].
//
// It runs after the STATIC read because every state topic is keyed on the
// serial.
//
// It is a boot failure rather than a warning: a self-echo turns a state
// publish into a command, and the least diagnosable shape of that is a
// device that appears to change its own settings.
func (c *Coordinator) checkCommandDisjoint() error {
	root := c.deps.Cfg.MQTTTopic
	layout := hass.NewLayout(root)
	tp, _ := c.loadTopicParts()
	serial := tp.serial
	topics := []string{
		hass.ConnectedTopic(root),
		hass.OnlineTopic(root, serial),
		layout.Info(),
		layout.Maintenance("stats"),
	}
	for _, g := range c.deps.Catalog.Groups {
		for _, r := range c.deps.Catalog.ByGroup(g) {
			topics = append(topics, hass.StateTopic(c.deps.Cfg.MQTTTopic, serial, string(g), r.MQTT))
		}
	}
	for _, v := range c.deps.Virtual {
		topics = append(topics, hass.StateTopic(c.deps.Cfg.MQTTTopic, serial, v.Group, v.Key))
	}
	if c.deps.Cfg.EVCCEnable {
		topics = append(topics, evccTopics(tp)...)
	}
	if err := c.commands.CheckDisjoint(topics...); err != nil {
		return fmt.Errorf("coordinator: command routes are not disjoint from what this daemon publishes: %w", err)
	}
	return nil
}

// startupBackoff / startupMaxBackoff bound retryWithBackoff's wait
// between attempts. Vars, not consts, so tests can shorten them.
var (
	startupBackoff    = time.Second
	startupMaxBackoff = 30 * time.Second
)

// retryWithBackoff runs fn until it succeeds or ctx is cancelled,
// backing off exponentially (1 s → 30 s) between attempts and logging
// each failure under event. Returns ctx.Err() on cancellation.
//
// Every startup step that talks to a network peer goes through here:
// at boot an unreachable peer and a peer that is still coming up are
// indistinguishable, so retrying beats treating the first error as
// fatal.
func (c *Coordinator) retryWithBackoff(ctx context.Context, event string, fn func(context.Context) error, attrs ...slog.Attr) error {
	backoff := startupBackoff
	maxBackoff := startupMaxBackoff
	for {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		logAttrs := slices.Concat(attrs, []slog.Attr{
			slog.String("err", err.Error()),
			slog.Duration("retry_in", backoff),
		})
		c.deps.Logger.LogAttrs(ctx, slog.LevelWarn, event, logAttrs...)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxBackoff)
	}
}

// onMessage handles one delivery on the Home Assistant birth topic: the
// document is sent again, in case the broker no longer holds the retained copy
// because somebody cleared it. (A broker that restarted without its store drops
// the link, and the reconnect sends the document.)
func (c *Coordinator) onMessage(msg *mqtt.Message) {
	if msg.Topic != c.hassStatusTopic || string(msg.Payload) != publisher.BirthPayload {
		return
	}
	c.deps.Logger.Info("coordinator.hass_birth_seen")
	c.birthSeen.Store(true)
	c.wakeDiscovery()
}

// onSet handles one routed `set` publish.
//
// The route is "<name>/set/+/+/+", so [publisher.Command.Wildcards] is
// exactly [serial, group, mqtt_key]. The serial is checked against this
// process's own rather than ignored: one broker can carry several
// inverters, and a command addressed to a sibling's serial is not this
// daemon's to execute.
//
// The payload arrives normalised ([publisher.CommandRouter.HandleSet]), and
// [Coordinator.setValue] applies the §5.3 conversions on top of everything
// the write path accepted before. A request this daemon cannot read is
// logged at warn with its topic and payload and goes no further; one it
// can is written, and a write that then fails is logged the same way by
// [Coordinator.writeWorker].
//
// It runs on a router worker, not the transport's read loop, and it still
// hands the write to the bounded drop-oldest queue rather than touching
// Modbus inline — the queue's policy (drop the OLDEST pending command) is
// what keeps a dragged Home Assistant slider ending on the value the user
// released it at, and the router's own FIFO does not have it.
func (c *Coordinator) onSet(_ context.Context, cmd publisher.Command, v publisher.SetValue) {
	tp, ok := c.loadTopicParts()
	if !ok {
		// `connected` is not 2 yet, so nobody should count on it.
		c.refuseSet(cmd, errNotReadYet)
		return
	}
	if len(cmd.Wildcards) != 3 {
		return
	}
	serial, mqttKey := cmd.Wildcards[0], cmd.Wildcards[2]
	if serial != tp.serial {
		return // addressed to another inverter on the same broker
	}
	value, err := c.setValue(mqttKey, v)
	if err != nil {
		c.refuseSet(cmd, err)
		return
	}
	// Errors are already logged by enqueueWrite; the MQTT path has no
	// caller to report back to.
	_ = c.enqueueWrite(writeReq{
		mqttKey: mqttKey,
		value:   value,
		topic:   cmd.Topic,
		payload: string(cmd.Payload),
	})
}

// refuseSet logs and reports a command that goes no further.
func (c *Coordinator) refuseSet(cmd publisher.Command, err error) {
	c.deps.Logger.Warn(diag.EventSetRejected,
		slog.String("topic", cmd.Topic),
		slog.String("payload", string(cmd.Payload)),
		slog.String("err", err.Error()))
	c.reportRefusal(cmd.Topic, string(cmd.Payload), diag.EventSetRejected, err.Error())
}

// errNotReadYet refuses a command that arrives before the inverter has named
// its serial number: the topic cannot be checked against it.
var errNotReadYet = errors.New("coordinator: the inverter has not been read yet")

// errStructuredSet refuses a `set` payload that is a JSON object without
// `val`, or an array: no item of this bridge takes structured parameters.
var errStructuredSet = errors.New("coordinator: structured set payload, this item takes a plain value")

// setValue turns a normalised `set` value into the string the write path
// takes, applying mqtt-smarthome §5.3 on top of what it accepted before:
//
//   - a switch (a switch register, or a synthetic "active" switch):
//     true/false, 1/0, on/off, yes/no in any case, written as the
//     register's hass_payload_on/off ("1"/"0");
//   - a register with value items: its token (the English label) in any
//     case, or a label in either language, written as that token;
//   - everything else, and anything the conversions above do not read
//     — a numeric enum code, a switch value "5" — unchanged: the write path
//     (modbus.EncodeWrite) accepts or refuses it.
func (c *Coordinator) setValue(mqttKey string, v publisher.SetValue) (string, error) {
	if v.Structured() {
		return "", errStructuredSet
	}
	if _, ok := c.virtualByKey[mqttKey]; ok {
		if on, err := v.Bool(); err == nil {
			return boolText(on, "1", "0"), nil
		}
		return v.Text, nil
	}
	reg := c.deps.Catalog.FindByMQTT(mqttKey)
	switch {
	case reg == nil:
		// Unknown key: the write path refuses it with ErrUnknownRegister,
		// which writeWorker logs with the topic and payload.
	case reg.HassValueItems != nil:
		if token, err := v.Enum(hass.ValueItemsEnum(reg), true); err == nil {
			return token, nil
		}
	case isBoolRegister(reg):
		if on, err := v.Bool(); err == nil {
			return boolText(on, orDefault(reg.HassPayloadOn, "1"), orDefault(reg.HassPayloadOff, "0")), nil
		}
	}
	return v.Text, nil
}

func boolText(on bool, onText, offText string) string {
	if on {
		return onText
	}
	return offText
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// enqueueWrite puts req on the write queue, making room by dropping the
// OLDEST pending command when the queue is full.
//
// Dropping the newest (what a plain non-blocking send does) strands the
// inverter on an intermediate value: dragging a Home Assistant slider
// emits a burst of commands, and the one that must survive is the value
// the user released it at — the last one. The oldest entry is the most
// stale, so it is the one worth losing.
//
// The attempt count is bounded because several producers (the MQTT
// dispatch goroutine, web handler goroutines) can race here; without
// the bound a pathological interleaving could spin.
func (c *Coordinator) enqueueWrite(req writeReq) error {
	const maxAttempts = 8
	log := c.deps.Logger
	req.at = c.deps.Now()
	for range maxAttempts {
		select {
		case c.writeQueue <- req:
			return nil
		default:
		}
		select {
		case dropped := <-c.writeQueue:
			log.Warn("coordinator.write_queue_full_dropped_oldest",
				slog.String("dropped_mqtt_key", dropped.mqttKey),
				slog.String("dropped_value", dropped.value),
				slog.String("mqtt_key", req.mqttKey))
			replyTo(dropped, ErrWriteSuperseded)
		default:
		}
	}
	log.Warn(diag.EventWriteQueueFull, slog.String("mqtt_key", req.mqttKey))
	c.reportRefusal(req.topic, req.payload, diag.EventWriteQueueFull, "queue full")
	return ErrWriteQueueFull
}

// connectModbus retries the initial Modbus connect with bounded
// exponential backoff until it succeeds or ctx is cancelled. Later
// disconnects are already retried forever by modbusWatchdog; the
// boot-time connect gets the same resilience so an inverter gateway
// that is still rejoining the network (e.g. power-outage recovery)
// doesn't kill the daemon. Cancellation returns ctx.Err().
//
// Each attempt is a diagnostic step: the first failure ends the start
// report (modbus-unreachable), later ones are connection attempts.
func (c *Coordinator) connectModbus(ctx context.Context) error {
	return c.retryWithBackoff(ctx, "coordinator.modbus_connect_retry", func(ctx context.Context) error {
		start := c.deps.Now()
		err := c.deps.Modbus.Connect(ctx)
		c.linkStep(ctx, diag.StepConnect, start, err)
		return err
	})
}

// waitForStatic blocks until the STATIC group yields a usable serial
// number or the context is cancelled. It retries indefinitely, with a
// fixed wait between attempts.
//
// A failed read that poisoned the connection (a timeout, a unit-id
// mismatch) is reconnected before the next attempt: the watchdog that
// does this later is not running yet, and without it every retry failed
// with ErrNotConnected. The first failure the unit-id probe can explain
// runs it (once per process) and its finding goes into the report.
func (c *Coordinator) waitForStatic(ctx context.Context) error {
	log := c.deps.Logger
	for {
		start := c.deps.Now()
		err := c.tryInitFromStatic(ctx)
		if err == nil {
			c.linkStep(ctx, diag.StepStatic, start, nil)
			c.finishStartup()
			return nil
		}
		if endedByCaller(ctx, err) {
			return ctx.Err()
		}
		c.linkStep(ctx, diag.StepStatic, start, err, c.unitProbe(ctx, err)...)
		log.Warn("coordinator.static_init_retry",
			slog.String("err", err.Error()))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(staticRetry):
		}
		if !c.deps.Modbus.IsConnected() {
			if err := c.deps.Modbus.Connect(ctx); err != nil && !endedByCaller(ctx, err) {
				log.Warn("coordinator.modbus_reconnect_failed", slog.String("err", err.Error()))
			}
		}
	}
}

// staticRetry is the wait between two STATIC reads at start. A var, so
// tests can shorten it.
var staticRetry = 10 * time.Second

// tryInitFromStatic does one STATIC read and takes the inverter's identity
// from it. Without a usable serial number it is an error and the caller
// retries; firmware and equipment may come later (followIdentity).
func (c *Coordinator) tryInitFromStatic(ctx context.Context) error {
	id, err := c.readIdentity(ctx)
	if err != nil {
		return err
	}
	c.loadMemory(id.serial)
	c.loadEVCC(id.serial)
	// From here on commands are accepted.
	c.topicBase.Store(topicParts{root: c.deps.Cfg.MQTTTopic, serial: id.serial})
	c.setIdentity(id)
	return nil
}

// topicParts is the "<mqtt_topic>" root and the inverter serial, stored
// together because every state topic is rendered from both.
//
// They travel as one value rather than as two atomics: the serial is
// written once by Run and read by the poll goroutines, and a reader that
// could observe a new serial against an old root would publish under a
// topic tree that never existed.
type topicParts struct{ root, serial string }

// loadTopicBase returns the "<mqtt_topic>/<serial>" topic prefix, or
// "" while static initialisation has not completed yet. Safe to call
// from any goroutine.
func (c *Coordinator) loadTopicBase() string {
	tp, ok := c.loadTopicParts()
	if !ok {
		return ""
	}
	return tp.root + "/" + tp.serial
}

// loadTopicParts returns the two levels every state and command topic is
// built from, and whether static initialisation has completed. Safe to
// call from any goroutine.
func (c *Coordinator) loadTopicParts() (topicParts, bool) {
	tp, ok := c.topicBase.Load().(topicParts)
	return tp, ok
}

// buildBundle renders the one retained device document this daemon
// publishes, and refuses to publish anything at all if it does not hold up.
//
// It runs after [hass.Discovery.Initialize], whenever the identity changed,
// because the node id and
// the device block are both keyed on the serial the STATIC read supplies.
// discovery.Contain is asked here: a document-level error, or a document
// with no component left, withholds the document (Home Assistant would
// discard it in silence); a single bad component costs only that entity,
// as it does in Home Assistant itself.
//
// The failure is deterministic (the catalogue does not change at run
// time), so discoverySent is left true and discoveryLoop does not
// spin on it.
func (c *Coordinator) buildBundle() {
	log := c.deps.Logger
	c.haBundle = nil
	bundle, err := hass.RenderBundle(c.deps.HASS, hass.BundleOrigin(version.Version))
	if err != nil {
		log.Error("coordinator.discovery_bundle_render", slog.String("err", err.Error()))
		c.discoverySent.Store(true)
		return
	}
	// Contain is what the publish path applies (publisher.Config.Contain);
	// asking it here logs what it withholds once, at build time.
	contained := discovery.Contain(bundle, discovery.ContainOptions{})
	if err := contained.Err(); err != nil {
		log.Error("coordinator.discovery_bundle_invalid",
			slog.String("node_id", bundle.NodeID),
			slog.String("err", err.Error()))
		c.discoverySent.Store(true)
		return
	}
	for _, key := range slices.Sorted(maps.Keys(contained.Withheld)) {
		log.Error("coordinator.discovery_component_withheld",
			slog.String("node_id", bundle.NodeID),
			slog.String("component", key))
	}
	c.haBundle = bundle
	c.haBundleTopic = hass.BundleConfigTopic(c.ha().Prefix(), c.deps.HASS)
	log.Info("coordinator.discovery_bundle_built",
		slog.String("topic", c.haBundleTopic),
		slog.Int("components", len(bundle.Components)))
}

// publishDiscovery writes the retained device document — ONE message
// carrying every entity.
//
// A connection that is replaced while the publish is in flight is not lost: the
// generation sampled before the publish must be unchanged afterwards, or
// discoverySent stays false and the discovery loop runs again.
func (c *Coordinator) publishDiscovery(ctx context.Context) {
	if c.deps.HASS == nil || c.haBundle == nil {
		return
	}
	log := c.deps.Logger
	gen := c.discoveryGen.Load()
	if !c.bundleFitsBroker() {
		return
	}
	written, err := c.ha().PublishBundle(ctx, c.haBundle)
	if err != nil {
		log.Warn("coordinator.discovery_publish",
			slog.String("topic", c.haBundleTopic),
			slog.String("err", err.Error()))
		c.discoverySent.Store(false)
		return
	}
	c.discoverySent.Store(true)
	if c.discoveryGen.Load() != gen {
		// Compared after the store: a reconnect between the two would have its
		// own false overwritten.
		c.discoverySent.Store(false)
		return
	}
	// written=false is the dedup gate at work: an unchanged document costs
	// nothing on the wire.
	log.Info("coordinator.discovery_sent",
		slog.Int("entries", len(c.haBundle.Components)),
		slog.Bool("written", written))
}

// bundleFitsBroker reports whether the device document can reach the
// broker at all, asked before the publish rather than found out by it.
//
// go-mqtt enforces the CONNACK Maximum Packet Size the broker advertised
// and refuses a larger publish locally. The document of the shipped
// catalogue is ~76 KB, so a broker limited to 65535 bytes does not take it,
// and the operator should read why rather than find the entities missing.
//
// A broker that advertises no limit, an MQTT 3.1.1 link, and a composition
// root that wires no hooks all answer "unknown", which skips the check. The
// size is the MQTT client's own count of the PUBLISH packet
// ([Deps.PublishSize]), not an estimate with a margin.
func (c *Coordinator) bundleFitsBroker() bool {
	if c.deps.BrokerMaxPacketSize == nil || c.deps.PublishSize == nil {
		return true
	}
	maxPacket, known := c.deps.BrokerMaxPacketSize()
	if !known || maxPacket == 0 {
		return true
	}
	payload, err := json.Marshal(c.haBundle)
	if err != nil {
		// Unreachable: buildBundle already rendered and validated it. If it
		// ever is reached, withholding is the same answer buildBundle gives.
		c.deps.Logger.Error("coordinator.discovery_bundle_marshal",
			slog.String("err", err.Error()))
		c.discoverySent.Store(true)
		return false
	}
	// QoS 0 on the wire: DiscoveryQoS is go-hamqtt's at-most-once sentinel.
	n, err := c.deps.PublishSize(c.haBundleTopic, payload, mqtt.QoS0)
	if err != nil || n < 0 {
		// The publish would fail the same way; let it, and log it there.
		return true
	}
	size := uint64(n) //nolint:gosec // G115: n >= 0 is checked above.
	if size <= uint64(maxPacket) {
		return true
	}
	c.deps.Logger.Error("coordinator.discovery_bundle_too_large",
		slog.String("topic", c.haBundleTopic),
		slog.Uint64("bytes", size),
		slog.Uint64("broker_maximum", uint64(maxPacket)),
		slog.String("consequence",
			"the device document is withheld; raise the broker's maximum packet size"))
	// Deterministic for this connection, so the republisher must not spin
	// on it. A reconnect renegotiates the limit and clears this.
	c.discoverySent.Store(true)
	return false
}

// discoveryTick is how often an unsent document is tried again.
const discoveryTick = 5 * time.Second

// discoveryLoop waits HASS_BIRTH_GRACETIME, so that a Home Assistant starting
// alongside sees the document, and then keeps the document on the broker: again
// after a birth, a reconnect, a failed publish, and when the inverter's
// identity has changed (a firmware update).
//
// Not publisher.Runtime.WatchBirth: that subscribes at the runtime's QoS
// (0) where this daemon subscribes the birth topic at QoS 1.
func (c *Coordinator) discoveryLoop(ctx context.Context) error {
	log := c.deps.Logger
	grace := c.deps.Cfg.HASSBirthGracetimeDuration()
	log.Info("coordinator.hass_birth_wait", slog.Duration("for", grace))
	select {
	case <-ctx.Done():
		return nil
	case <-time.After(grace):
	}
	var built *identity
	for {
		if id := c.ident.Load(); id != built {
			c.deps.HASS.Initialize(id.serial, id.firmware, id.equipment)
			if built == nil {
				// A register asking for a platform the builder cannot emit
				// would otherwise be polled and published with no entity ever
				// appearing and nothing in the log to say why.
				for _, note := range c.deps.HASS.Diagnostics() {
					log.Warn("coordinator.discovery_diag", slog.String("note", note))
				}
			}
			built = id
			c.discoverySent.Store(false)
			c.buildBundle()
		}
		if c.birthSeen.Swap(false) {
			// Republish sends what PublishBundle would leave out as
			// unchanged on this connection.
			if n, err := c.ha().Republish(ctx); err != nil {
				log.Warn("coordinator.discovery_republish", slog.Int("sent", n), slog.String("err", err.Error()))
			}
		}
		if !c.discoverySent.Load() {
			c.publishDiscovery(ctx)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-c.discWake:
		case <-time.After(discoveryTick):
		}
	}
}

// wakeDiscovery signals the discovery loop; it never blocks.
func (c *Coordinator) wakeDiscovery() { wake(c.discWake) }

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// watchdogTick is the Modbus watchdog period. A var so tests can shorten it.
var watchdogTick = 5 * time.Second

// modbusWatchdog re-runs Connect when the transport reports a closed
// socket. The transport itself "poisons" the connection on any I/O
// error so a closed conn is the canonical "needs reconnect" signal. Every new
// connection is confirmed before it is used. It returns only when ctx ends, or
// when another inverter answers.
func (c *Coordinator) modbusWatchdog(ctx context.Context) error {
	log := c.deps.Logger
	// One line for an outage, not two every few seconds.
	quiet := false
	failed := func(event string, err error) {
		level := slog.LevelWarn
		if quiet {
			level = slog.LevelDebug
		}
		quiet = true
		log.Log(ctx, level, event, slog.String("err", err.Error()))
	}
	replaced := func(err error) error {
		log.Error("coordinator.inverter_replaced", slog.String("err", err.Error()))
		c.confirmed.Store(false)
		c.updateUpstream(ctx)
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-c.replaced:
			return replaced(err)
		case <-c.linkWake:
		case <-time.After(watchdogTick):
		}
		if !c.deps.Modbus.IsConnected() {
			c.answering.Store(false)
			c.linkMu.Lock()
			c.confirmed.Store(false)
			c.linkMu.Unlock()
			c.linkGen.Add(1)
			c.updateUpstream(ctx)
			start := c.deps.Now()
			err := c.deps.Modbus.Connect(ctx)
			if err != nil && endedByCaller(ctx, err) {
				return nil
			}
			c.linkStep(ctx, diag.StepReconnect, start, err)
			if err != nil {
				failed("coordinator.modbus_reconnect_failed", err)
				continue
			}
		}
		if c.confirmed.Load() {
			continue
		}
		switch err := c.confirmInverter(ctx); {
		case errors.Is(err, ErrInverterReplaced):
			return replaced(err)
		case err != nil && endedByCaller(ctx, err):
			return nil
		case err != nil:
			failed("coordinator.inverter_silent", err)
		default:
			quiet = false
			log.Info("coordinator.modbus_reconnected")
			c.noteConfirmed(ctx)
			c.evccReconnected()
			c.armRelinked()
		}
	}
}

// writeRetries / writeRetryDelay bound the writeWorker's retry of a
// transient failure. A lost answer closes the connection, so a retry first
// waits for the next one, at most writeLinkWait for the whole command, so that
// an inverter that is away does not hold the queue hostage. Vars, not consts,
// so tests can shorten them.
var (
	writeRetries    = 3
	writeRetryDelay = time.Second
	writeLinkWait   = 10 * time.Second
)

// commandMaxAge is how long a command may wait behind others. Carried out
// later, it would meet a situation it was not meant for. The battery mode is
// exempt: the worker applies the mode last wanted, whenever it was queued.
const commandMaxAge = 2 * time.Minute

// writeWorker drains the queue of inbound commands (HA /set publishes
// and web UI writes), calling WriteRegisterByMQTT for each. We process
// sequentially because the Modbus client serialises wire transactions
// anyway, so parallelism here would only deepen the queue without
// speeding the inverter up.
func (c *Coordinator) writeWorker(ctx context.Context) error {
	log := c.deps.Logger
	c.writeWorkerUp.Store(true)
	defer c.writeWorkerUp.Store(false)
	for {
		select {
		case <-ctx.Done():
			return nil
		case req := <-c.writeQueue:
			err := c.carryOut(ctx, req)
			replyTo(req, err)
			if err != nil {
				attrs := []any{
					slog.String("mqtt_key", req.mqttKey),
					slog.String("value", req.value),
					slog.String("err", err.Error()),
				}
				if req.topic != "" {
					// A failed `set` is logged with its topic and payload
					// (mqtt-smarthome §3.3).
					attrs = append(attrs, slog.String("topic", req.topic), slog.String("payload", req.payload))
				}
				log.Warn("coordinator.write_failed", attrs...)
				if !req.retry {
					c.reportCommand(ctx, req, err)
				}
				continue
			}
			log.Info("coordinator.write_ok",
				slog.String("mqtt_key", req.mqttKey),
				slog.String("value", req.value))
		}
	}
}

// carryOut performs one queued write, unless it waited too long or nobody
// waits for it any more.
func (c *Coordinator) carryOut(ctx context.Context, req writeReq) error {
	select {
	case <-req.gone:
		return errWriteAbandoned
	default:
	}
	if req.mqttKey != batteryModeWriteKey && c.deps.Now().Sub(req.at) > commandMaxAge {
		return ErrWriteTooOld
	}
	return c.dispatchWriteRetrying(ctx, req)
}

// dispatchWriteRetrying performs one queued write, retrying a transient
// transport failure a few times. A command that lands in the watchdog's
// reconnect window (or any other momentarily poisoned connection) used
// to be dropped without a trace — Home Assistant showed the new value
// while the inverter kept the old one, until the next poll snapped the
// entity back.
func (c *Coordinator) dispatchWriteRetrying(ctx context.Context, req writeReq) error {
	log := c.deps.Logger
	var err error
	wait := writeLinkWait
	for attempt := 1; attempt <= writeRetries; attempt++ {
		if c.linkReady() {
			err = c.dispatchWrite(ctx, req.mqttKey, req.value)
		} else {
			err = modbus.ErrNotConnected
		}
		if err == nil || !isTransientWriteErr(err) {
			return err
		}
		if attempt == writeRetries {
			break
		}
		log.Warn("coordinator.write_retry",
			slog.String("mqtt_key", req.mqttKey),
			slog.String("value", req.value),
			slog.Int("attempt", attempt),
			slog.String("err", err.Error()))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(writeRetryDelay):
		}
		if !c.waitForLink(ctx, &wait) {
			return err
		}
	}
	return err
}

// waitForLink waits for a confirmed connection and takes the time from left. It
// reports whether there is one.
func (c *Coordinator) waitForLink(ctx context.Context, left *time.Duration) bool {
	const step = 50 * time.Millisecond
	for !c.linkReady() {
		if *left <= 0 || ctx.Err() != nil {
			return false
		}
		wake(c.linkWake)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(step):
			*left -= step
		}
	}
	return true
}

// endedByCaller reports whether err is ctx ending rather than a Modbus
// fault. Since go-modbus v0.3.0 a call cut short by the caller's
// context matches context.Canceled or context.DeadlineExceeded, and those
// are tested before anything else: the I/O error stays wrapped, so such an
// error can also match os.ErrDeadlineExceeded, which alone means the
// inverter missed MODBUS_TIMEOUT.
func endedByCaller(ctx context.Context, err error) bool {
	return ctx.Err() != nil &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

// isTransientWriteErr reports whether a failed write is worth another
// attempt. The reader's typed rejections (unknown register, read-only,
// unparseable value, pseudo-register) and context errors are final —
// retrying them only burns queue time. Everything else is a
// transport-level failure (a poisoned connection, a timed-out
// round-trip) and gets another shot.
func isTransientWriteErr(err error) bool {
	switch {
	case errors.Is(err, modbus.ErrUnknownRegister),
		errors.Is(err, modbus.ErrNotWritable),
		errors.Is(err, modbus.ErrValueParse),
		errors.Is(err, modbus.ErrPseudoUnsupported),
		errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded):
		return false
	}
	return true
}

// --- string helpers (avoid pulling "strings" for one predicate) ----------

func startsWith(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// isTopicSafe reports whether s can be embedded as a single MQTT topic
// level: no control characters (including NUL), no '/' level separator
// and no '+'/'#' wildcards, all of which either break topic matching
// or make every derived topic an invalid publish topic. Every real
// (alphanumeric) inverter serial passes.
func isTopicSafe(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == '/' || r == '+' || r == '#' {
			return false
		}
	}
	return true
}

func splitPath(s string) []string {
	var out []string
	start := 0
	for i := range len(s) {
		if s[i] == '/' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

// ha returns the Home Assistant plane for the current broker connection.
//
// Never store the result across a call that can block on the broker: a
// reconnect may swap it underneath, and acting on the old one is exactly
// the defect [Coordinator.resetHAPlane] exists to remove.
func (c *Coordinator) ha() *publisher.Runtime { return c.haRuntime.Load() }

// resetHAPlane replaces the Home Assistant runtime with a fresh one, so
// everything it remembers is scoped to the connection that earned it.
//
// publisher.Runtime remembers what it has declared (the document's bytes,
// which gate the republish), what it has superseded and what it has
// announced — statements about a broker, not about this process. A broker
// that came back without its retained store holds no document while the
// memo says it does, so the device would never be re-announced. Replacing
// the whole runtime instead of resetting fields keeps that structural: a
// field the library adds later is covered the day it is added.
//
// The old runtime is closed, and the swap is atomic because the
// republisher goroutine may be reading it. A publish in flight on the old
// runtime cannot mark discovery sent for the new connection:
// [Coordinator.PublishOnline] bumps discoveryGen.
func (c *Coordinator) resetHAPlane() {
	fresh := c.deps.NewHARuntime()
	if fresh == nil {
		c.deps.Logger.Error("coordinator.ha_runtime_reset_failed",
			slog.String("err", "Deps.NewHARuntime returned nil"))
		return
	}
	if old := c.haRuntime.Swap(fresh); old != nil {
		old.Close()
	}
}

// PublishOnline (re)announces this daemon on a broker connection. Wired to
// the MQTT lifecycle's OnConnect hook, so it runs on every (re)connect and
// not only at boot: the will only fires on ungraceful death, and without a
// matching announcement a single network blip would leave
// `<name>/connected` at 0 for the rest of the daemon's uptime.
//
// mqtt-smarthome 2.0 asks for four things on every (re)connect, and this is
// where all four happen:
//
//   - `<name>/connected` at the current level — 2 while the inverter is
//     reachable, 1 while it is not ([Coordinator.announceConnected]);
//   - `<name>/info` (§6);
//   - every status item again, so a broker that came back without its
//     retained store is complete (§3.2). [publisher.StatePublisher.Republish]
//     re-sends the cached objects unchanged, original `ts` included: the
//     replay is the same observation re-delivered, not a new one. Up to
//     1.x this hook reopened the dedup gate and waited for the next poll,
//     which for the hourly `static` group meant an hour without values;
//   - the Home Assistant plane rebuilt ([Coordinator.resetHAPlane]) and the
//     discovery document re-sent.
//
// resetHAPlane plus the discoverySent clear is the same argument for the
// DISCOVERY plane — the broker that forgot the state plane forgot the
// retained device document too. The generation bump is what keeps a
// publish that is already in flight on the connection being replaced from
// marking the new one done.
//
// The inverter's reachability is read HERE, and the device's `online` item
// published with it BEFORE the replay, which re-sends what was offered last:
// an inverter that dropped, or came back, while the broker was away must not
// be replayed at its reachability from before the outage. Publishing first
// also refreshes the cache, so the replay then carries the current value too.
func (c *Coordinator) PublishOnline(ctx context.Context) {
	c.resetHAPlane()
	c.discoveryGen.Add(1)
	c.discoverySent.Store(false)
	c.wakeDiscovery()
	up := c.inverterUp()
	c.announceConnected(ctx, up)
	if c.deps.Instance != nil {
		if err := c.deps.Instance.AnnounceInfo(ctx); err != nil {
			c.deps.Logger.Log(ctx, c.publishLevel(), "coordinator.info_failed", slog.String("err", err.Error()))
		}
	}
	c.publishDeviceOnline(ctx, up)
	if _, err := c.deps.StatePlane.Republish(ctx); err != nil {
		c.deps.Logger.Log(ctx, c.publishLevel(), "coordinator.state_republish_failed", slog.String("err", err.Error()))
	}
	c.retireFormer(ctx)
}

// announceConnected publishes `<name>/connected` on a fresh runtime. The
// runtime starts at 1, so an inverter already known reachable is a 1 → 2
// transition SetConnected publishes; otherwise AnnounceOnline publishes the
// 1. Either way exactly one message, never a 1 that a 2 then overwrites —
// which Home Assistant would show as every entity flickering unavailable
// on each reconnect.
func (c *Coordinator) announceConnected(ctx context.Context, up bool) {
	rt := c.ha()
	var err error
	if up {
		_, err = rt.SetConnected(ctx, discovery.ConnectedOperational)
	} else {
		err = rt.AnnounceOnline(ctx)
	}
	if err != nil {
		c.deps.Logger.Warn("coordinator.online_failed", slog.String("err", err.Error()))
	}
}

// updateUpstream reports the inverter's reachability on both topics that carry
// it: `<name>/connected` (2 reachable, 1 not; spec §3.1) and, once the serial
// is known, the device's `<name>/status/<serial>/online`.
//
// Called after every group read and by the watchdog around each reconnect. Both
// writes are no-ops when nothing changed, so calling it often costs nothing on
// the wire.
func (c *Coordinator) updateUpstream(ctx context.Context) {
	up := c.inverterUp()
	level := discovery.ConnectedBroker
	if up {
		level = discovery.ConnectedOperational
	}
	if _, err := c.ha().SetConnected(ctx, level); err != nil {
		c.deps.Logger.Log(ctx, c.publishLevel(), "coordinator.connected_failed",
			slog.Int("level", level), slog.String("err", err.Error()))
	}
	c.publishDeviceOnline(ctx, up)
}

// publishDeviceOnline writes the device's `<name>/status/<serial>/online`
// item, once the serial is known. Deduplicated on its value by the state
// plane, so an unchanged reachability costs nothing on the wire.
func (c *Coordinator) publishDeviceOnline(ctx context.Context, up bool) {
	tp, ok := c.loadTopicParts()
	if !ok {
		return
	}
	topic := hass.OnlineTopic(tp.root, tp.serial)
	if _, err := c.deps.StatePlane.PublishStatus(ctx, topic,
		publisher.Observation{Value: up, At: c.deps.Now()}); err != nil {
		c.deps.Logger.Log(ctx, c.publishLevel(), "coordinator.publish_failed",
			slog.String("topic", topic), slog.String("err", err.Error()))
	}
}

// PublishOffline marks this daemon unavailable on a clean shutdown. The
// Last Will only fires on an ungraceful disconnect, so a graceful
// DISCONNECT must announce offline explicitly or the retained
// `<name>/connected` stays at 1 or 2 for a daemon that is gone.
func (c *Coordinator) PublishOffline(ctx context.Context) {
	if err := c.ha().AnnounceOffline(ctx); err != nil {
		c.deps.Logger.Warn("coordinator.offline_failed", slog.String("err", err.Error()))
	}
}

// stopCommands takes the command subscription down. Failures are logged:
// a broker that will not accept the UNSUBSCRIBE is about to lose the
// connection anyway.
func (c *Coordinator) stopCommands(ctx context.Context) {
	if err := c.commands.Stop(ctx); err != nil {
		c.deps.Logger.Warn("coordinator.command_stop_failed", slog.String("err", err.Error()))
	}
}

// publishLevel is the level a refused publish is logged at. While the broker
// is away every one is refused; the connection's own log says so once, and a
// reconnect sends them all.
func (c *Coordinator) publishLevel() slog.Level {
	if c.deps.BrokerConnected != nil && !c.deps.BrokerConnected() {
		return slog.LevelDebug
	}
	return slog.LevelWarn
}
