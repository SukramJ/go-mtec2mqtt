// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

// Command mtec2mqtt is the M-TEC Energybutler → MQTT bridge daemon.
//
// It loads its configuration from $XDG_CONFIG_HOME/mtec2mqtt/config.yaml
// (or a path supplied via --config), opens a Modbus-TCP connection to
// the inverter, opens an MQTT session to the configured broker, and
// publishes register values plus Home Assistant auto-discovery
// payloads on the schedule defined by the REFRESH_* config keys.
//
// The daemon installs SIGINT/SIGTERM handlers so a `Ctrl-C` or systemd
// stop cleanly cancels every in-flight transaction before exiting.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/SukramJ/go-bridgeui"
	"github.com/SukramJ/go-bridgeui/diagreport"
	"golang.org/x/sync/errgroup"

	"sukramj.dev/go-hamqtt/discovery"
	"sukramj.dev/go-hamqtt/publisher"
	hagomqtt "sukramj.dev/go-hamqtt/publisher/gomqtt"
	"sukramj.dev/go-mqtt"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/coordinator"
	"github.com/SukramJ/go-mtec2mqtt/internal/diag"
	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
	"github.com/SukramJ/go-mtec2mqtt/internal/state"
	"github.com/SukramJ/go-mtec2mqtt/internal/version"
	"github.com/SukramJ/go-mtec2mqtt/internal/web"
)

const (
	registersFilename = "registers.yaml"
	clientIDBase      = "mtec2mqtt-"
)

func main() {
	configPath := flag.String("config", "",
		"explicit config.yaml path (defaults to the standard search order)")
	registersPath := flag.String("registers", "",
		"explicit registers.yaml path (defaults next to the binary)")
	showVersion := flag.Bool("version", false, "print build info and exit")
	healthcheck := flag.Bool("healthcheck", false,
		"probe the local web UI health endpoint and exit 0 (healthy) or 1; container HEALTHCHECK hook")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.String())
		return
	}
	if *healthcheck {
		os.Exit(runHealthcheck(*configPath))
	}

	// One level variable behind the one handler, so DEBUG and the
	// mqtt-smarthome `maintenance/set/loglevel` command move the level the
	// daemon actually logs at rather than building a second logger. It
	// governs the console only: the capture keeps every debug record for
	// the diagnostic reports, whatever the level. The redactor masks
	// attributes keyed like secrets and every known secret value (the
	// passwords) — on the console and in the reports alike.
	level := &slog.LevelVar{}
	redactor := diagreport.NewRedactor()
	redactor.AddSecretKey(diag.SecretKeys...)
	console := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level, ReplaceAttr: redactAttr(redactor)})
	capture := diagreport.NewCapture(console, diagreport.CaptureOptions{Redactor: redactor})
	logger := slog.New(capture)
	slog.SetDefault(logger)
	logger.Info("mtec2mqtt.boot", slog.String("build", version.String()))

	// A SIGTERM cancels, and so does the maintenance `restart` inside run.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, *configPath, *registersPath, logger, level, capture)
	cancel()
	if fatalErr(err) {
		logger.Error("mtec2mqtt.fatal", slog.String("err", err.Error()))
		os.Exit(1)
	}
}

// fatalErr reports whether err is a genuine failure rather than the
// normal outcome of a cancelled run context. A SIGINT/SIGTERM that
// lands during the startup phase (HASS birth gracetime, static-read
// retries, connect retries) surfaces as context.Canceled; exiting 1
// for that would make systemd record a clean `systemctl stop` as a
// unit failure.
func fatalErr(err error) bool {
	return err != nil && !errors.Is(err, context.Canceled)
}

// run is the testable entry point: returns a non-nil error on any
// startup or runtime failure, nil on clean shutdown.
//
// It keeps diagnostic reports: one for the start, whose steps are the
// config, the broker's TLS, the register catalogue, the broker, the
// Modbus connect and the STATIC read (the last two the coordinator's),
// and those the coordinator cuts later. capture nil (tests) keeps none.
//
// The web page comes first and nothing waits for the broker: without it the
// page shows the inverter and names what is missing.
func run(ctx context.Context, configPath, registersPath string, logger *slog.Logger, level *slog.LevelVar, capture *diagreport.Capture) (err error) {
	var cfgRef atomic.Pointer[config.Config]
	var catalogSize atomic.Int64
	traffic := &diag.Traffic{}
	var reports *diagreport.Store
	// heads carries each kept report's head to `<name>/maintenance/report`
	// once the broker is up, without holding up the operation.
	var heads *diagreport.Heads
	if capture != nil {
		heads = diagreport.NewHeads()
		heads.Logger = logger
		reports = openReports(logger, capture, &cfgRef, func() int { return int(catalogSize.Load()) }, heads.Offer)
	}
	startup := diag.NewStartup(beginStartup(reports), traffic)
	// A start report still open when run returns never reached the STATIC
	// read: the run was stopped (its error, or a cancellation).
	defer func() {
		if err == nil {
			startup.Finish(context.Canceled)
			return
		}
		startup.Finish(err)
	}()

	// --- config ---
	// What the reports must leave out, before anything can log it; the
	// computer's names before the first path is logged, and a refused
	// configuration's too, because the error quotes its values.
	startup.Recorder().Identify("config", diag.MachineIdentifiers()...)
	leaveOut := func(cfg *config.Config) []string {
		if capture != nil {
			capture.Redactor().AddSecret(diag.Secrets(cfg)...)
		}
		ids := diag.Identifiers(cfg)
		startup.Recorder().Identify("config", ids...)
		return ids
	}
	step := startup.Recorder().Step(diag.StepConfig)
	cfg, err := loadConfig(configPath, logger)
	if refused, ok := errors.AsType[*config.ValidationError](err); ok && refused.Config != nil {
		leaveOut(refused.Config)
	}
	step.End(err)
	if err != nil {
		return err
	}
	cfgRef.Store(cfg)
	ids := leaveOut(cfg)
	if cfg.Debug {
		level.Set(slog.LevelDebug)
	}
	for _, key := range cfg.Removed() {
		logger.Warn("mtec2mqtt.config_key_removed",
			slog.String("key", key),
			slog.String("removed_in", "3.0.0"),
			slog.String("action", "ignored; remove the key from the configuration"))
	}
	// TLS is opt-in via MQTT_TLS. Built here, at start-up, so an unusable
	// MQTT_TLS_CA stops the daemon with the file named instead of failing
	// every handshake in the reconnect loop. The server name is always
	// set (tls.Client does not infer it from the dialed address), and
	// verification is only disabled when the operator explicitly set
	// MQTT_TLS_INSECURE — never by default.
	step = startup.Recorder().Step(diag.StepMQTTTLS)
	tlsConfig, err := cfg.MQTTTLSConfig()
	step.End(err)
	if err != nil {
		return err
	}
	if cfg.MQTTTLS && cfg.MQTTTLSInsecure {
		logger.Warn("mtec2mqtt.mqtt_tls_insecure",
			slog.String("effect", "broker certificate NOT verified; anyone on the path can impersonate the broker"),
			slog.String("action", "set MQTT_TLS_CA to your broker's CA instead"))
	}
	for _, key := range cfg.IgnoredTLSKeys() {
		logger.Warn("mtec2mqtt.config_key_ignored",
			slog.String("key", key),
			slog.String("reason", "has no effect while MQTT_TLS is false"))
	}
	if layout := hass.NewLayout(cfg.MQTTTopic); !layout.Conformant() {
		// Kept verbatim — refusing it would break the installation on
		// upgrade — but said once, because a tool scanning `+/info` for
		// mqtt-smarthome adapters cannot see this instance.
		logger.Warn("mtec2mqtt.mqtt_topic_multi_level",
			slog.String("mqtt_topic", cfg.MQTTTopic),
			slog.String("effect", "runs outside mqtt-smarthome 2.0 §3; invisible to a +/info scan"))
	}

	// --- registers ---
	step = startup.Recorder().Step(diag.StepCatalog)
	catalog, err := loadCatalog(registersPath, logger)
	step.End(err)
	if err != nil {
		return err
	}
	catalogSize.Store(int64(len(catalog.All)))

	// The inverter's records name it, so its reports find them: the
	// coordinator and the Modbus client log under one subject.
	inverterLog := logger.With(slog.String("subject", diag.Subject))

	// cancel is also the mqtt-smarthome `maintenance/set/restart` path: the
	// same graceful shutdown a SIGTERM takes — the coordinator stops,
	// PublishOffline writes `connected` 0, the process exits 0 — and the
	// supervisor starts it again.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// --- modbus ---
	modbusClient := modbus.New(modbus.Config{
		Host:    cfg.ModbusIP,
		Port:    cfg.ModbusPort,
		UnitID:  cfg.ModbusSlave,
		Timeout: cfg.ModbusTimeoutDuration(),
		Logger:  inverterLog,
		// Every request's head (function, unit id, register range,
		// result, duration; never a value) for the reports' messages.
		Observer: traffic.Observe,
	})
	reader := modbus.NewReader(modbusClient, catalog)

	// --- home assistant runtime (LWT, retained configs, supersede) ---
	//
	// Built BEFORE the MQTT client, because the Last Will is part of
	// CONNECT and the will is this runtime's statement: Will() returns the
	// same topic and the same two payloads AnnounceOnline and
	// AnnounceOffline write, and publisher.Config refuses a StatusTopic
	// that disagrees with its Layout's Bridge(). So the bridge structurally
	// cannot configure a will no published entity references — with one, a
	// hard crash writes where nothing reads it and every entity in Home
	// Assistant stays available forever, showing the last value it ever saw.
	//
	// The status topic is `<name>/connected` (hass.ConnectedTopic), the
	// SAME topic all 100 entities read their bridge-level availability
	// from, and its will payload is 0. It is deliberately NOT under the
	// serial: the marker is published at CONNECT, before the STATIC read
	// that learns the serial number.
	//
	// The client it publishes through does not exist yet, so the transport
	// is wired in below, before anything connects.
	// A FACTORY, not an instance. publisher.Runtime remembers what it has
	// published, which is a statement about one broker connection; the
	// coordinator builds a fresh one on every (re)connect, see
	// coordinator.Coordinator.resetHAPlane.
	//
	// Every runtime this returns answers Will() identically — the will is
	// derived from the config and from nothing else — which is what lets
	// the will be read here, before the MQTT client exists, and still be
	// the same statement the runtime makes later.
	haLink := &deferredTransport{}
	haConfig := coordinator.HARuntimeConfig(cfg, logger)
	newHARuntime := func() *publisher.Runtime { return publisher.New(haLink, haConfig) }

	// One instance built here, for the two answers that are pure config and
	// are needed before the coordinator exists: the Last Will (part of
	// CONNECT) and the state plane's transport and logger. It publishes no
	// discovery config of its own and holds none of the per-connection
	// memory above.
	bootRuntime := newHARuntime()
	defer bootRuntime.Close()
	will, err := bootRuntime.Will()
	if err != nil {
		return fmt.Errorf("mtec2mqtt: mqtt will: %w", err)
	}

	// --- mqtt ---
	clientID := clientIDBase + cfg.MQTTTopic

	mqttClient := mqtt.NewTCPClient(mqtt.TCPConfig{
		BrokerURL:  cfg.MQTTBrokerURL(),
		ClientID:   clientID,
		Username:   cfg.MQTTLogin,
		Password:   cfg.MQTTPassword,
		KeepAlive:  60 * time.Second,
		CleanStart: true,
		// Every field from Will(), none of them a literal here. A literal
		// would be a second statement of the availability policy that has
		// to agree with the library's.
		Will: &mqtt.Will{
			Topic:   will.Topic,
			Payload: will.Payload,
			QoS:     mqtt.QoS(will.QoS),
			Retain:  will.Retain,
		},
		TLSConfig: tlsConfig,
		Logger:    logger,
	})
	// Circuit breaker between the coordinator and the broker: during a
	// degraded-broker phase (TCP link up, acks missing) publishes fail
	// fast with mqtt.ErrCircuitOpen instead of each stalling on the ack
	// timeout, and bounded half-open probes test recovery. Defaults: 5
	// consecutive broker-side failures open the circuit, recovery is
	// probed after 30s. The lifecycle's reconnect loop stays in charge
	// of the link itself.
	breaker := mqtt.NewBreaker(mqttClient, mqtt.BreakerConfig{
		OnStateChange: func(from, to mqtt.BreakerState) {
			logger.Warn("mtec2mqtt.mqtt_breaker_state",
				slog.String("from", from.String()),
				slog.String("to", to.String()))
		},
	})
	mqttLifecycle := newMQTTLifecycle(mqttClient, breaker)
	// The runtime publishes through the breaker and subscribes around it,
	// for the same reason the coordinator's client is split: breaking the
	// subscribe path would only delay resubscription after a reconnect
	// without preventing anything.
	haLink.wire(hagomqtt.Split(breaker, mqttClient))

	// --- state plane ---
	//
	// Every value is an mqtt-smarthome 2.0 status object, {"val","ts","lc"},
	// deduplicated on `val` and retained. StateFor inherits the runtime's
	// transport and logger; the QoS it is stated, not inherited — QoS 0,
	// what this bridge has always published its state at and what the
	// convention asks for (§4). publisher.QoS's zero value means *unset*,
	// so the field is written out (coordinator.StateQoS).
	//
	// CommandFilters is the one thing the library can check that this
	// bridge could not: a state topic falling inside this process's own
	// `set` subscription would be echoed back into its own command handler.
	// The filter is stated once, in hass.CommandFilter, and read by the
	// router route and by this guard.
	//
	// PulseQoS is stated for the same reason, although this bridge
	// publishes no pulses: it is the one field in publisher whose default
	// is QoS 0, and the library warns at construction when a plane states
	// one QoS and not the other (`publisher.state.pulse_qos_unstated`).
	statePlane := publisher.StateFor(bootRuntime, publisher.StateConfig{
		QoS:            coordinator.StateQoS,
		PulseQoS:       coordinator.StateQoS,
		Encoding:       discovery.StatusObjectEncoding,
		CommandFilters: []string{hass.CommandFilter(cfg.MQTTTopic), hass.EVCCCommandFilter(cfg.MQTTTopic)},
		Logger:         logger,
	})

	// --- mqtt-smarthome instance: <name>/info and the maintenance topics ---
	//
	// Restart is honoured only where a supervisor starts the process again
	// after a clean exit: MTEC_SUPERVISED decides when set (1/true, 0/false;
	// the unit of script/install.sh sets 1), otherwise Kubernetes or a
	// container marker counts. Anything else refuses it at warn, because
	// without a supervisor a restart is a stop.
	//
	// `maintenance/set/report` cuts the inverter's device report when the
	// reports are kept; the profile reader is the coordinator's, set below
	// before MQTT starts.
	var commands map[string]publisher.MaintenanceHandler
	deviceReports := &bridgeui.DeviceReports{Store: reports, Logger: logger}
	if reports != nil {
		commands = map[string]publisher.MaintenanceHandler{"report": reportCommand(ctx, deviceReports)}
	}
	instance := publisher.NewInstance(haLink, publisher.InstanceConfig{
		Layout:              hass.NewLayout(cfg.MQTTTopic),
		Name:                hass.OriginName,
		Version:             version.Version,
		Extra:               instanceInfo(cfg),
		MaintenanceDisabled: !cfg.MQTTMaintenance,
		SetLogLevel:         publisher.LevelVarSetter(level),
		Supervised:          publisher.DetectSupervised(config.EnvPrefix + "SUPERVISED"),
		Shutdown:            cancel,
		StatsInterval:       publisher.StatsInterval(cfg.MQTTStatsInterval),
		Commands:            commands,
		Logger:              logger,
	})

	// --- hass discovery (optional) ---
	// The synthetic charge/discharge "active" switches are defined once
	// and shared: the discovery builder advertises them to HA while the
	// coordinator implements their toggle/restore write logic.
	virtualSwitches := hass.DefaultVirtualSwitches(cfg.ChargeActiveValue, cfg.DischargeActiveValue)
	var hassDiscovery *hass.Discovery
	if cfg.HASSEnable {
		hassDiscovery = hass.New(cfg.MQTTTopic, catalog, cfg.Language, virtualSwitches, cfg.DeviceName)
		hassDiscovery.IncludeSerialInUniqueIDs(cfg.HassUniqueIDIncludeSerial)
	}

	// --- web ui (optional) ---
	// The store is only allocated when the UI is on; without it the
	// coordinator skips value caching entirely and stays a pure MQTT
	// bridge.
	var store *state.Store
	if cfg.WebEnable {
		store = state.New()
	}

	// --- coordinator ---
	maxPacket, publishSize := packetHooks(mqttClient)
	brokerUp := make(chan struct{})
	c := coordinator.New(coordinator.Deps{
		Cfg:     cfg,
		Catalog: catalog,
		Modbus:  modbusClient,
		Reader:  reader,
		// Publish is gated by the circuit breaker, while
		// Subscribe/Unsubscribe go straight to the client —
		// subscriptions are startup-path calls with their own
		// SUBACK-bounded wait and must not be rejected during a
		// publish-side broker brownout.
		MQTT:            mqtt.SplitClient(breaker, mqttClient),
		HASS:            hassDiscovery,
		Logger:          inverterLog,
		Store:           store,
		Virtual:         virtualSwitches,
		DataDir:         diag.DataDir(os.Getenv),
		NewHARuntime:    newHARuntime,
		StatePlane:      statePlane,
		Instance:        instance,
		BrokerUp:        brokerUp,
		BrokerConnected: mqttClient.IsConnected,
		// The broker's advertised Maximum Packet Size and the client's own
		// PUBLISH size, wired together by packetHooks: the device document's
		// size is checked before the publish rather than by it.
		BrokerMaxPacketSize: maxPacket,
		PublishSize:         publishSize,
		Reports:             reports,
		Startup:             startup,
		Traffic:             traffic,
		Identifiers:         ids,
		Probe:               unitProbe(cfg, catalog),
	})

	deviceReports.Onboarding = c.Onboarding()
	// Registered before Start so the first connect announces too. The
	// will only fires on ungraceful death; without a matching birth
	// publish a single network blip would leave the retained availability
	// topic stuck at 0 for the rest of the daemon's uptime.
	mqttLifecycle.OnConnect(func(hookCtx context.Context) {
		c.PublishOnline(hookCtx)
	})
	g, gctx := errgroup.WithContext(ctx)
	if cfg.WebEnable {
		webCfg := webConfig(cfg)
		webCfg.Logger, webCfg.Reports = logger, reports
		if reports != nil {
			webCfg.Onboarding = c.Onboarding()
		}
		webSrv := web.New(webCfg, c)
		g.Go(func() error { return webSrv.Run(gctx) })
	}
	// The broker's first refusal ends the start report (the retries go on): a
	// broker that never answers leaves a report that says why.
	step = startup.Recorder().Step(diag.StepMQTT)
	g.Go(func() error {
		err := startMQTT(gctx, mqttLifecycle, time.Second, 30*time.Second, logger, func(err error) {
			step.End(err)
			startup.Finish(err)
		})
		step.End(err)
		if err != nil {
			return fmt.Errorf("mtec2mqtt: mqtt start: %w", err)
		}
		close(brokerUp)
		// `<name>/maintenance/stats`, retained, until shutdown. A failed
		// publish (broker away) is retried at the next tick by the library;
		// ErrStatsOff means maintenance or the interval is off.
		go func() { _ = instance.RunStats(gctx) }()
		if heads != nil && instance.Maintenance() {
			go func() {
				_ = heads.Run(gctx, func(pctx context.Context, body []byte) error {
					return instance.PublishMaintenance(pctx, body, "report")
				})
			}()
		}
		return nil
	})
	g.Go(func() error { return c.Run(gctx) })
	err = g.Wait()

	// Bounded, so a hung broker cannot block shutdown. A clean DISCONNECT
	// suppresses the will, so say 0 ourselves first — past an open breaker,
	// which would keep back just this message.
	stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stopCancel()
	if mqttClient.IsConnected() {
		breaker.Reset()
		c.PublishOffline(stopCtx)
	}
	_ = mqttLifecycle.Stop(stopCtx)
	waitFor(stopCtx, deviceReports.Wait)
	return err
}

// waitFor waits for wait to return, until ctx ends.
func waitFor(ctx context.Context, wait func()) {
	done := make(chan struct{})
	go func() {
		wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// webConfig is the web server's part of the configuration.
func webConfig(cfg *config.Config) web.Config {
	return web.Config{
		Bind:           cfg.WebBind,
		User:           cfg.WebUser,
		Password:       cfg.WebPassword,
		AllowedHosts:   cfg.WebAllowedHosts,
		TrustedProxies: cfg.WebTrustedProxyPrefixes(),
		AllowedPeers:   webPeers(cfg),
		Language:       cfg.Language,
	}
}

// webPeers are the addresses that may open the page: WEB_ALLOWED_PEERS and,
// when that is set, the bridge's own, because --healthcheck asks the page
// from there: loopback, and the address in WEB_BIND.
func webPeers(cfg *config.Config) []netip.Prefix {
	peers := cfg.WebAllowedPeerPrefixes()
	if len(peers) == 0 {
		return nil
	}
	peers = append(peers, netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"))
	if bind, err := netip.ParseAddrPort(cfg.WebBind); err == nil && !bind.Addr().IsUnspecified() {
		addr := bind.Addr().Unmap().WithZone("")
		peers = append(peers, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return peers
}

// packetClient is what [packetHooks] reads off the MQTT client.
type packetClient interface {
	ConnectResult() (mqtt.ConnectResult, bool)
	PublishSize(topic string, payload []byte, qos mqtt.QoS, opts ...mqtt.PublishOption) (int, error)
}

// packetHooks builds the coordinator's two device-document preflight hooks
// from one client, so they cannot be wired apart: the coordinator skips the
// preflight when either is nil. The broker's Maximum Packet Size is
// renegotiated on every CONNACK; it is absent on an MQTT 3.1.1 link and on a
// broker that sets no limit, and absent is not small, so the preflight is
// then skipped. The size is go-mqtt's own count of the PUBLISH packet
// (TCPClient.PublishSize, v1.9.0).
func packetHooks(client packetClient) (
	maxPacket func() (uint32, bool),
	publishSize func(topic string, payload []byte, qos mqtt.QoS) (int, error),
) {
	maxPacket = func() (uint32, bool) {
		res, ok := client.ConnectResult()
		if !ok {
			return 0, false
		}
		return res.MaximumPacketSize, true
	}
	publishSize = func(topic string, payload []byte, qos mqtt.QoS) (int, error) {
		return client.PublishSize(topic, payload, qos)
	}
	return maxPacket, publishSize
}

// instanceInfo is the project's own `<name>/info` fields (mqtt-smarthome
// §6 allows them beside the spec's): where the inverter is reached, and
// whether Home Assistant discovery is on. Static — `info` is published on
// every connect, before the STATIC read that learns the serial, so the
// serial is not one of them.
func instanceInfo(cfg *config.Config) map[string]any {
	return map[string]any{
		"modbus":       net.JoinHostPort(cfg.ModbusIP, strconv.Itoa(cfg.ModbusPort)),
		"ha_discovery": cfg.HASSEnable,
	}
}

// mqttStarter is the subset of [*mqtt.Lifecycle] that startMQTT
// drives, narrowed so tests can inject first-connect failures.
type mqttStarter interface {
	Start(ctx context.Context) error
}

// startMQTT retries the lifecycle's synchronous first broker connect
// with bounded exponential backoff until it succeeds or ctx is
// cancelled. [mqtt.Lifecycle.Start] makes exactly one connect attempt
// and only runs its reconnect loop after that first success, so a
// broker that is still booting (power-outage recovery: mosquitto and
// this daemon starting simultaneously) must be retried here instead
// of being treated like a fatal configuration error.
//
// The first failure is handed to failed (nil: none): it ends the start
// report, whose MQTT step then names the broker's error, while the retry
// goes on.
func startMQTT(ctx context.Context, lc mqttStarter, backoff, maxBackoff time.Duration, logger *slog.Logger, failed func(error)) error {
	for {
		err := lc.Start(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if failed != nil {
			failed(fmt.Errorf("mtec2mqtt: mqtt start: %w", err))
			failed = nil
		}
		logger.Warn("mtec2mqtt.mqtt_start_retry",
			slog.String("err", err.Error()),
			slog.Duration("retry_in", backoff))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxBackoff)
	}
}

// runHealthcheck implements the container HEALTHCHECK hook: it loads
// the same config the daemon runs with and probes the web UI's
// /api/health endpoint. Exit 0 means healthy — or "no signal
// available" (web UI disabled, config unreadable), so the hook stays a
// no-op instead of flapping a container whose operator turned the UI
// off. Exit 1 means the daemon should be serving but does not answer.
func runHealthcheck(configPath string) int {
	cfg, err := loadConfig(configPath, slog.New(slog.DiscardHandler))
	if err != nil || !cfg.WebEnable {
		return 0
	}
	host, port, err := net.SplitHostPort(cfg.WebBind)
	if err != nil {
		return 0
	}
	// A wildcard bind is reachable via loopback from inside the
	// container; an explicit host is probed as configured.
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://"+net.JoinHostPort(host, port)+"/api/health", http.NoBody)
	if err != nil {
		return 1
	}
	if cfg.WebUser != "" && cfg.WebPassword != "" {
		req.SetBasicAuth(cfg.WebUser, cfg.WebPassword)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK {
		return 0
	}
	return 1
}

// loadConfig finds and parses the daemon's YAML config. An explicit
// --config flag overrides the standard search order so the daemon can
// run from anywhere without relying on env vars.
//
// When no config file is supplied or located, the config is built from
// MTEC_* environment variables and defaults alone. The Home Assistant
// add-on (and env-only `docker run`) drives every setting via MTEC_*
// env and ships no file, so a missing file must not be fatal — Validate
// still enforces the required values (MODBUS_IP, MQTT_SERVER, …).
func loadConfig(explicit string, logger *slog.Logger) (*config.Config, error) {
	env := config.OSEnv{}
	path := explicit
	if path == "" {
		if located, ok := config.Locate(env); ok {
			path = located
		}
	}
	if path == "" {
		cfg, err := config.Load(strings.NewReader(""), env)
		if err != nil {
			return nil, err
		}
		logger.Info("mtec2mqtt.config_loaded", slog.String("path", "(environment only)"))
		return cfg, nil
	}
	logger.Info("mtec2mqtt.config_loaded", slog.String("path", path))
	return config.LoadFile(path, env)
}

// loadCatalog finds registers.yaml. Search order:
//
//  1. --registers flag
//  2. directory next to the binary (os.Executable)
//  3. current working directory
//
// The catalog lives outside the binary so an operator can patch
// register definitions without recompiling — matches the explicit
// design choice not to embed YAML assets.
func loadCatalog(explicit string, logger *slog.Logger) (*registers.Map, error) {
	path := explicit
	if path == "" {
		path = locateRegisters()
	}
	if path == "" {
		return nil, fmt.Errorf("mtec2mqtt: no %s found (place next to the binary or pass --registers): %w",
			registersFilename, diag.ErrCatalogMissing)
	}
	m, notes, err := registers.Load(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return nil, fmt.Errorf("%w: %w", err, diag.ErrCatalogMissing)
	}
	if err != nil {
		return nil, err
	}
	for _, d := range notes {
		logger.Warn("mtec2mqtt.catalog_diag", slog.String("note", d))
	}
	logger.Info("mtec2mqtt.catalog_loaded",
		slog.String("path", path),
		slog.Int("registers", len(m.All)))
	return m, nil
}

func locateRegisters() string {
	candidates := []string{}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), registersFilename))
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, registersFilename))
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// errTransportNotWired is returned by a [deferredTransport] used before
// its client was supplied. A programming error, reported rather than
// panicked because the caller is a publish path and the daemon losing one
// config message is better than the daemon dying.
var errTransportNotWired = errors.New("mtec2mqtt: transport used before the client was wired")

// deferredTransport is a [publisher.Transport] whose client is supplied
// after construction.
//
// It exists for one ordering constraint, and it is a real one: the Last
// Will is part of CONNECT, so the MQTT client must be built with it —
// while the will itself is [publisher.Runtime.Will]'s answer, which is
// what makes the will's topic and the availability topic all 100 entities
// reference provably one string. One of the two has to be built first, and
// making it the runtime is what keeps the will a single statement instead
// of a literal here that has to agree with a literal in the library.
//
// wire is called before the lifecycle connects, so nothing can reach a
// method here beforehand. The field is guarded anyway: once connected it
// is read from the transport's read loop (the sweep's snapshot window) and
// from the poll path at the same time.
type deferredTransport struct {
	mu sync.RWMutex
	tr publisher.Transport
}

// wire supplies the transport. Calling it twice is a programming error and
// the last call wins; nothing in this daemon does.
func (d *deferredTransport) wire(tr publisher.Transport) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tr = tr
}

func (d *deferredTransport) target() (publisher.Transport, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.tr == nil {
		return nil, errTransportNotWired
	}
	return d.tr, nil
}

// Publish implements [publisher.Transport].
func (d *deferredTransport) Publish(ctx context.Context, topic string, payload []byte, qos byte, retain bool) error {
	tr, err := d.target()
	if err != nil {
		return err
	}
	return tr.Publish(ctx, topic, payload, qos, retain)
}

// Subscribe implements [publisher.Transport].
func (d *deferredTransport) Subscribe(ctx context.Context, filter string, qos byte, h publisher.Handler) error {
	tr, err := d.target()
	if err != nil {
		return err
	}
	return tr.Subscribe(ctx, filter, qos, h)
}

// Unsubscribe implements [publisher.Transport].
func (d *deferredTransport) Unsubscribe(ctx context.Context, filter string) error {
	tr, err := d.target()
	if err != nil {
		return err
	}
	return tr.Unsubscribe(ctx, filter)
}

// newMQTTLifecycle builds the client's reconnect lifecycle with the
// breaker's Reset as its first OnConnect callback, ahead of every
// announcement registered after it. A connection drop fails each QoS 1
// publish in flight with ErrConnectionLost, and each counts, so one drop
// can leave the circuit open although the link is back; go-mqtt v1.9.0
// recommends Breaker.Reset from Lifecycle.OnConnect for exactly this.
func newMQTTLifecycle(client mqtt.Connector, breaker *mqtt.Breaker) *mqtt.Lifecycle {
	lc := mqtt.NewLifecycle(mqtt.DefaultLifecycle(), client)
	lc.OnConnect(func(context.Context) { breaker.Reset() })
	return lc
}

// beginStartup opens the start report; without a store it is nil, and a
// nil recorder records nothing.
func beginStartup(reports *diagreport.Store) *diagreport.Recorder {
	if reports == nil {
		return nil
	}
	return reports.Begin(diagreport.KindStartup, diagreport.Begin{Trigger: "start", Global: true})
}

// unitProbe is the coordinator's unit-id probe: it reads the serial number
// register, which the bridge needs at start anyway, under MODBUS_SLAVE and the
// common unit ids (diag.ProbeUnits).
func unitProbe(cfg *config.Config, catalog *registers.Map) func(context.Context) diagreport.Finding {
	reg := catalog.FindByMQTT("serial_no")
	if reg == nil || !reg.IsModbus() {
		return nil
	}
	count := max(reg.Length, 1)
	return func(ctx context.Context) diagreport.Finding {
		return diag.Probe{
			Host: cfg.ModbusIP, Port: cfg.ModbusPort, Configured: cfg.ModbusSlave,
			Timeout: cfg.ModbusTimeoutDuration(), Address: reg.Address, Count: uint16(count), //nolint:gosec // a register's length is a few words
		}.Run(ctx)
	}
}

// reportCommand is `<name>/maintenance/set/report`: the bridge serves one
// inverter, so any payload cuts its device report, in the background under
// the daemon's ctx — the handler's own ends when it returns — one at a
// time.
func reportCommand(ctx context.Context, reports *bridgeui.DeviceReports) publisher.MaintenanceHandler {
	return func(context.Context, publisher.SetValue) { reports.Request(ctx, coordinator.WebDeviceID) }
}

// openReports opens the diagnostic report store in diag.Dir; with a directory
// that cannot be used the store keeps the reports in memory and logs it.
func openReports(logger *slog.Logger, capture *diagreport.Capture, cfg *atomic.Pointer[config.Config], catalogSize func() int, onReport func(diagreport.Summary)) *diagreport.Store {
	reports, err := diagreport.Open(diagreport.Options{
		Dir:         diag.Dir(os.Getenv),
		Bridge:      diag.Bridge(),
		Capture:     capture,
		Catalog:     diag.Catalog(),
		Classifiers: []diagreport.Classifier{diag.Classify},
		Describe:    diag.Describe,
		Environment: diag.Environment(cfg.Load, catalogSize),
		OnReport:    onReport,
		Logger:      logger,
	})
	if err != nil {
		// Open fails on invalid options only, which are fixed above.
		panic("diagreport: " + err.Error())
	}
	return reports
}

// redactAttr masks a log attribute keyed like a secret and every known
// secret value in a string attribute, for the console.
func redactAttr(r *diagreport.Redactor) func([]string, slog.Attr) slog.Attr {
	return func(_ []string, a slog.Attr) slog.Attr {
		if r.SecretKey(a.Key) {
			return slog.String(a.Key, diagreport.Redacted)
		}
		if a.Value.Kind() == slog.KindString {
			if s := a.Value.String(); s != "" {
				if red := r.Text(s); red != s {
					return slog.String(a.Key, red)
				}
			}
		}
		return a
	}
}
