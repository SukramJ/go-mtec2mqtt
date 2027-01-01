// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"sukramj.dev/go-hamqtt/publisher"

	"github.com/SukramJ/go-mtec2mqtt/internal/evcc"
	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
)

// This file implements the shared evcc profile (internal/evcc): the grid,
// PV and battery meters derived from every group read, and the battery
// mode command.
//
// A battery mode other than normal puts the inverter into an operation mode
// (register 50000): 258, Economic mode, to hold and 259, UPS mode, to charge.
// What the inverter does in them is not verified here, see
// [evcc.CodeEconomic]. The mode the inverter was in before is remembered and
// written back when evcc returns to normal, so the operator's own setting
// survives. What that needs is an [evccRecord], kept in the data directory
// and stored before every write: a write whose answer is lost may have been
// applied, and the process may end at any time.
//
// Rules:
//
//   - The write worker applies the mode last accepted ([evccRecord.Wanted]),
//     not the one a queue entry was made for, so the last command wins.
//   - Normal is owed until it is carried out: a failed one is tried again
//     after a reconnect and periodically ([Coordinator.evccLoop]).
//   - A mode the operator chose meanwhile stays. Normal writes only while
//     the inverter reports an operation mode the bridge itself sent; any
//     other one is somebody else's choice, and the mode to restore is
//     forgotten. A later hold or charge starts from that choice.

// modeKey is the MQTT key of the inverter operation mode (register 50000).
const modeKey = "mode"

// batteryModeWriteKey routes a battery mode through the write queue. It
// cannot collide with a register key: those have no slash.
var batteryModeWriteKey = evcc.Group + "/" + evcc.BatteryMode.String()

// evccState is the battery mode as commanded through the profile.
type evccState struct {
	// applyMu keeps two callers from changing the mode at the same time
	// (without a write worker, web writes run on their own goroutines).
	applyMu sync.Mutex

	mu  sync.Mutex
	rec evccRecord
	// path is the record's file, "" without a data directory. unsaved says
	// that the last attempt to store it failed.
	path    string
	unsaved bool
	// savedCommand is the LastCommand in the file.
	savedCommand time.Time
	// shown is the mode the web UI has.
	shown string
	// early is the last command that came before the serial was known.
	early *earlyEVCC
	// retryAt and backoff space the attempts of [Coordinator.evccLoop].
	retryAt time.Time
	backoff time.Duration
}

// current is the battery mode to publish: normal only when the bridge knows
// that it holds nothing, and unknown while it cannot tell.
func (s *evccState) current() evcc.Mode {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.rec.held() && s.rec.Applied != "":
		return s.rec.Applied
	case s.rec.held(), s.rec.OriginUnknown:
		return evcc.StatusUnknown
	}
	return evcc.ModeNormal
}

// record returns a copy to read from. Restore and Sent are replaced, never
// changed in place.
func (s *evccState) record() evccRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rec
}

// retrySoon makes the next attempt of [Coordinator.evccLoop] due at at and
// starts the backoff again. The caller holds mu.
func (s *evccState) retrySoon(at time.Time) {
	s.retryAt, s.backoff = at, evccRetryFirst
}

// updateEVCC changes the record and stores it. A record that cannot be
// stored stays in memory; evccLoop tries again.
func (c *Coordinator) updateEVCC(change func(*evccRecord)) {
	c.evcc.mu.Lock()
	defer c.evcc.mu.Unlock()
	change(&c.evcc.rec)
	c.saveEVCCLocked()
}

// saveEVCCLocked stores the record. The caller holds evcc.mu.
func (c *Coordinator) saveEVCCLocked() {
	s := &c.evcc
	if s.path == "" {
		return
	}
	if err := saveEVCCRecord(s.path, &s.rec); err != nil {
		if !s.unsaved {
			c.deps.Logger.Warn("coordinator.evcc_state_not_stored",
				slog.String("err", err.Error()),
				slog.String("consequence", "after a restart the battery mode may not find back to normal"))
		}
		s.unsaved = true
		return
	}
	s.unsaved = false
	s.savedCommand = s.rec.LastCommand
}

// loadEVCC takes up the battery mode of an earlier run. It runs before the
// serial is known to the commands, and both ways a battery mode can come in,
// [Coordinator.onEVCCSet] and [Coordinator.Write], refuse one until then.
func (c *Coordinator) loadEVCC(serial string) {
	path := evccRecordPath(c.deps.DataDir, serial)
	rec, ok, err := loadEVCCRecord(path, serial)
	if err != nil {
		c.deps.Logger.Warn("coordinator.evcc_state_ignored", slog.String("err", err.Error()))
		c.setAside(path, err)
	}
	removeLeftovers(c.deps.DataDir)
	if !ok {
		rec = evccRecord{Version: evccRecordVersion, Serial: serial, OriginUnknown: true}
	}
	if now := c.deps.Now(); rec.LastCommand.After(now) {
		rec.LastCommand = now // the computer's clock was set back
	}
	c.evcc.mu.Lock()
	c.evcc.path = path
	c.evcc.rec = rec
	c.evcc.savedCommand = rec.LastCommand
	c.evcc.retrySoon(time.Time{})
	c.evcc.mu.Unlock()
}

// startEVCC settles the battery mode once the inverter is known. It reports
// whether evccLoop has to run.
func (c *Coordinator) startEVCC(ctx context.Context) bool {
	rec := c.evcc.record()
	if !c.deps.Cfg.EVCCEnable {
		if !rec.held() {
			return false
		}
		// Nobody is left to send normal.
		c.deps.Logger.Info("coordinator.evcc_disabled_while_held", slog.String("mode", string(rec.Applied)))
		c.updateEVCC(func(r *evccRecord) { r.Wanted = evcc.ModeNormal })
		return true
	}
	if c.deps.DataDir == "" {
		c.deps.Logger.Warn("coordinator.evcc_state_in_memory",
			slog.String("consequence", "after a restart the battery mode may not find back to normal; set MTEC_DATA_DIR"))
	}
	if rec.held() {
		c.deps.Logger.Info("coordinator.evcc_batterymode_resumed",
			slog.String("wanted", string(rec.Wanted)),
			slog.String("applied", string(rec.Applied)),
			slog.Int("restore", *rec.Restore))
	} else if rec.OriginUnknown {
		c.clearUnknownOrigin(ctx)
	}
	c.publishBatteryMode(ctx)
	return true
}

// forcedCode reports whether code is an operation mode the bridge uses to
// hold or charge the battery.
func forcedCode(code int) bool { return code == evcc.CodeEconomic || code == evcc.CodeUPS }

// clearUnknownOrigin reads the operation mode: any other than Economic and
// UPS shows that no earlier run left the battery held.
func (c *Coordinator) clearUnknownOrigin(ctx context.Context) {
	code, err := c.readMode(ctx)
	if err != nil || forcedCode(code) {
		return
	}
	c.updateEVCC(func(r *evccRecord) { r.OriginUnknown = false })
	c.publishBatteryMode(ctx)
}

// publishEVCC publishes the profile values derivable from one group read,
// with the read's timestamp.
func (c *Coordinator) publishEVCC(ctx context.Context, log *slog.Logger, tp topicParts, processed map[string]any, now time.Time) {
	if !c.deps.Cfg.EVCCEnable {
		return
	}
	derived := evcc.Derive(processed)
	values := make(map[string]any, len(derived))
	for item, v := range derived {
		// Rounded like the source register's own value.
		reg := c.deps.Catalog.FindByMQTT(evcc.SourceKey(item))
		values[item.String()] = reg.Round(v)
		c.publishEVCCValue(ctx, log, tp, item, values[item.String()], now)
	}
	c.storeEVCC(values, now)
}

func (c *Coordinator) publishEVCCValue(ctx context.Context, log *slog.Logger, tp topicParts, item evcc.Item, v any, now time.Time) {
	topic := hass.EVCCStateTopic(tp.root, tp.serial, item.Role, item.Key)
	if _, err := c.deps.StatePlane.PublishStatus(ctx, topic, publisher.Observation{Value: v, At: now}); err != nil {
		log.Log(ctx, c.publishLevel(), "coordinator.publish_failed", slog.String("topic", topic), slog.String("err", err.Error()))
	}
}

// storeEVCC mirrors profile values into the web UI as the group "evcc",
// keyed "role/key" (the topic path below evcc/).
func (c *Coordinator) storeEVCC(values map[string]any, now time.Time) {
	if c.deps.Store != nil && len(values) > 0 {
		c.deps.Store.UpdateGroup(evcc.Group, values, now)
	}
}

// publishBatteryMode publishes the battery mode in force.
func (c *Coordinator) publishBatteryMode(ctx context.Context) {
	tp, ok := c.loadTopicParts()
	if !ok || !c.deps.Cfg.EVCCEnable {
		return
	}
	mode, now := string(c.evcc.current()), c.deps.Now()
	c.publishEVCCValue(ctx, c.deps.Logger, tp, evcc.BatteryMode, mode, now)
	c.evcc.mu.Lock()
	shown := c.evcc.shown == mode
	c.evcc.shown = mode
	c.evcc.mu.Unlock()
	if !shown {
		c.storeEVCC(map[string]any{evcc.BatteryMode.String(): mode}, now)
	}
}

// evccTopics lists every topic the profile publishes.
func evccTopics(tp topicParts) []string {
	items := evcc.StatusItems()
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, hass.EVCCStateTopic(tp.root, tp.serial, it.Role, it.Key))
	}
	return out
}

// onEVCCSet handles one routed `<name>/set/<serial>/evcc/<role>/<key>`.
//
// evcc re-sends the battery mode (through its watchdog plugin), so a mode
// already in force only refreshes the timeout and goes no further.
func (c *Coordinator) onEVCCSet(ctx context.Context, cmd publisher.Command, v publisher.SetValue) {
	if c.holdEarlyEVCC(ctx, cmd, v) {
		return
	}
	tp, ok := c.loadTopicParts()
	if !ok || len(cmd.Wildcards) != 3 || cmd.Wildcards[0] != tp.serial {
		return
	}
	reject := func(err error) {
		c.deps.Logger.Warn("coordinator.set_rejected",
			slog.String("topic", cmd.Topic),
			slog.String("payload", string(cmd.Payload)),
			slog.String("err", err.Error()))
	}
	if (evcc.Item{Role: cmd.Wildcards[1], Key: cmd.Wildcards[2]}) != evcc.BatteryMode {
		reject(fmt.Errorf("%w: unknown command %s/%s", evcc.ErrCommand, cmd.Wildcards[1], cmd.Wildcards[2]))
		return
	}
	if v.Structured() {
		reject(errStructuredSet)
		return
	}
	mode, err := evcc.ParseMode(v.Text)
	if err != nil {
		reject(err)
		return
	}
	if !c.acceptBatteryMode(mode) {
		return
	}
	_ = c.enqueueWrite(writeReq{
		mqttKey: batteryModeWriteKey,
		value:   string(mode),
		topic:   cmd.Topic,
		payload: string(cmd.Payload),
	})
}

// earlyEVCC is a command of the profile that arrived before the inverter had
// named its serial number. evcc sends a normal only once without its watchdog
// plugin, and the battery would stay held.
type earlyEVCC struct {
	cmd publisher.Command
	v   publisher.SetValue
	at  time.Time
}

// holdEarlyEVCC keeps a command for replayEarlyEVCC and reports whether it was
// too early.
func (c *Coordinator) holdEarlyEVCC(_ context.Context, cmd publisher.Command, v publisher.SetValue) bool {
	s := &c.evcc
	s.mu.Lock()
	defer s.mu.Unlock()
	// Asked under mu: replayEarlyEVCC runs after the serial is set, so either it
	// sees the command or the command sees the serial.
	if _, ok := c.loadTopicParts(); ok {
		return false
	}
	s.early = &earlyEVCC{cmd: cmd, v: v, at: c.deps.Now()}
	c.deps.Logger.Info("coordinator.evcc_command_held", slog.String("topic", cmd.Topic),
		slog.String("payload", string(cmd.Payload)))
	return true
}

// replayEarlyEVCC carries out the command that came too early. A hold or charge
// that waited longer than commandMaxAge is dropped, a normal never.
func (c *Coordinator) replayEarlyEVCC(ctx context.Context) {
	s := &c.evcc
	s.mu.Lock()
	e := s.early
	s.early = nil
	s.mu.Unlock()
	if e == nil {
		return
	}
	if mode, err := evcc.ParseMode(e.v.Text); (err != nil || mode != evcc.ModeNormal) && c.deps.Now().Sub(e.at) > commandMaxAge {
		c.refuseSet(e.cmd, ErrWriteTooOld)
		return
	}
	c.onEVCCSet(ctx, e.cmd, e.v)
}

// acceptBatteryMode makes mode the wanted one and reports whether there is
// anything to do for it: a mode that is wanted but not confirmed is applied
// again, a normal as long as the inverter is owed its own mode.
func (c *Coordinator) acceptBatteryMode(mode evcc.Mode) bool {
	s := &c.evcc
	s.mu.Lock()
	defer s.mu.Unlock()
	now := c.deps.Now()
	r := &s.rec
	same := r.Wanted == mode || (r.Wanted == "" && mode == evcc.ModeNormal)
	settled := r.Applied == mode
	if mode == evcc.ModeNormal {
		settled = !r.held()
	}
	r.LastCommand = now
	if !same {
		r.Wanted = mode
		s.retrySoon(now.Add(evccRetryFirst))
	}
	// A repeat matters to the timeout only, and only roughly: evcc's watchdog
	// sends one every half its timeout (30 s with the snippet in docs/evcc.md),
	// and a write for each would wear out a memory card.
	timeout := c.deps.Cfg.EVCCBatteryModeTimeoutDuration()
	if !same || (mode != evcc.ModeNormal && timeout > 0 && now.Sub(s.savedCommand) >= timeout/4) {
		c.saveEVCCLocked()
	}
	return !same || !settled
}

// applyBatteryMode brings the inverter into the wanted battery mode. It reads
// the operation mode first, so a mode the inverter already has is not written
// again, and so the mode to restore is the one the inverter really had.
func (c *Coordinator) applyBatteryMode(ctx context.Context) error {
	c.evcc.applyMu.Lock()
	defer c.evcc.applyMu.Unlock()
	rec := c.evcc.record()
	switch {
	case rec.Wanted == "":
		return nil
	case rec.Wanted == evcc.ModeNormal && !rec.held():
		if rec.OriginUnknown {
			c.deps.Logger.Warn("coordinator.evcc_batterymode_nothing_to_restore",
				slog.String("consequence", "the inverter may still be in Economic or UPS mode; set its operation mode"))
		}
		c.updateEVCC(func(r *evccRecord) { r.Applied = evcc.ModeNormal })
		c.publishBatteryMode(ctx)
		return nil
	case rec.Wanted != evcc.ModeNormal && rec.Applied == rec.Wanted:
		return nil
	}
	code, err := c.readMode(ctx)
	if err != nil {
		return err
	}
	if rec.Wanted == evcc.ModeNormal {
		err = c.restoreMode(ctx, rec, code)
	} else {
		err = c.forceMode(ctx, rec, code)
	}
	c.publishBatteryMode(ctx)
	return err
}

// forceMode puts the inverter, now in the operation mode code, into the one
// for the wanted hold or charge.
func (c *Coordinator) forceMode(ctx context.Context, rec evccRecord, code int) error {
	want, _ := rec.Wanted.Code()
	restore, sent := rec.Restore, slices.Clone(rec.Sent)
	if restore == nil || !slices.Contains(sent, code) {
		restore, sent = &code, nil
	}
	if !slices.Contains(sent, want) {
		sent = append(sent, want)
	}
	c.updateEVCC(func(r *evccRecord) { r.Restore, r.Sent, r.Applied = restore, sent, "" })
	if code != want {
		if err := c.writeMode(ctx, want); err != nil {
			return err
		}
	}
	c.updateEVCC(func(r *evccRecord) { r.Sent, r.Applied = []int{want}, rec.Wanted })
	c.logBatteryMode(rec, want)
	return nil
}

// restoreMode ends a hold or charge of the inverter, now in the operation
// mode code.
func (c *Coordinator) restoreMode(ctx context.Context, rec evccRecord, code int) error {
	switch {
	case code == *rec.Restore:
	case slices.Contains(rec.Sent, code):
		// Until the answer is there the inverter may be in either mode, so a
		// hold or charge sent again meanwhile has to be carried out.
		c.updateEVCC(func(r *evccRecord) { r.Applied = "" })
		if err := c.writeMode(ctx, *rec.Restore); err != nil {
			return err
		}
		code = *rec.Restore
	default:
		c.deps.Logger.Info("coordinator.evcc_batterymode_operator_mode_kept",
			slog.Int("operation_mode", code), slog.Int("not_restored", *rec.Restore))
	}
	c.updateEVCC(func(r *evccRecord) {
		r.Restore, r.Sent, r.Applied = nil, nil, evcc.ModeNormal
		if !forcedCode(code) {
			r.OriginUnknown = false
		}
	})
	c.logBatteryMode(rec, code)
	return nil
}

func (c *Coordinator) logBatteryMode(rec evccRecord, code int) {
	c.deps.Logger.Info("coordinator.evcc_batterymode",
		slog.String("from", string(rec.Applied)),
		slog.String("to", string(rec.Wanted)),
		slog.Int("operation_mode", code))
}

// writeMode writes the inverter operation mode: one of the bridge's own, or
// one the inverter reported earlier, which the catalogue need not name.
func (c *Coordinator) writeMode(ctx context.Context, code int) error {
	if code < 0 || code > 0xFFFF {
		return fmt.Errorf("%w: operation mode %d", modbus.ErrValueParse, code)
	}
	raw := uint16(code)
	return c.writeConfirmed(func() error { return c.deps.Reader.WriteRawByMQTT(ctx, modeKey, raw) })
}

// readMode reads the inverter operation mode code.
func (c *Coordinator) readMode(ctx context.Context) (int, error) {
	reg := c.deps.Catalog.FindByMQTT(modeKey)
	if reg == nil || !reg.Writable {
		return 0, fmt.Errorf("%w: the battery mode needs the writable %q register in registers.yaml",
			modbus.ErrUnknownRegister, modeKey)
	}
	raw, err := c.deps.Reader.ReadRegister(ctx, reg.Key)
	if err != nil {
		return 0, err
	}
	code, ok := toInt(raw)
	if !ok {
		return 0, fmt.Errorf("%w: operation mode %v is not a number", modbus.ErrValueParse, raw)
	}
	return code, nil
}

// evccLoop looks after a hold or charge without a command: it returns the
// battery to normal when evcc has not re-sent the mode within
// EVCC_BATTERYMODE_TIMEOUT (0 = never), and tries a normal that is still owed
// again, at once after a reconnect and otherwise ever less often.
func (c *Coordinator) evccLoop(ctx context.Context) error {
	timeout := c.deps.Cfg.EVCCBatteryModeTimeoutDuration()
	tick := evccWatchdogMaxTick
	if timeout > 0 {
		tick = min(max(timeout/4, evccWatchdogMinTick), evccWatchdogMaxTick)
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if timeout > 0 {
			c.expireBatteryMode(timeout)
		}
		// Free while the broker has it; makes up a publish that failed.
		c.publishBatteryMode(ctx)
		up := c.linkReady()
		owed, unknown := c.evccDue(up)
		switch {
		case owed:
			_ = c.enqueueWrite(writeReq{mqttKey: batteryModeWriteKey, value: string(evcc.ModeNormal), retry: true})
		case unknown:
			c.clearUnknownOrigin(ctx)
		}
	}
}

// expireBatteryMode queues normal when a hold or charge was not re-sent
// within timeout.
func (c *Coordinator) expireBatteryMode(timeout time.Duration) {
	s := &c.evcc
	s.mu.Lock()
	now := c.deps.Now()
	mode, idle := s.rec.Wanted, now.Sub(s.rec.LastCommand)
	if mode == "" || mode == evcc.ModeNormal || idle <= timeout {
		s.mu.Unlock()
		return
	}
	s.rec.Wanted = evcc.ModeNormal
	s.retrySoon(now.Add(evccRetryFirst))
	c.saveEVCCLocked()
	s.mu.Unlock()
	c.deps.Logger.Warn("coordinator.evcc_batterymode_timeout",
		slog.String("mode", string(mode)),
		slog.Duration("idle", idle))
	_ = c.enqueueWrite(writeReq{mqttKey: batteryModeWriteKey, value: string(evcc.ModeNormal)})
}

// evccDue reports what is to be tried now: a normal that is owed, or a look
// at an operation mode of unknown origin. It also stores a record the disk
// refused before.
func (c *Coordinator) evccDue(up bool) (owed, unknown bool) {
	s := &c.evcc
	s.mu.Lock()
	defer s.mu.Unlock()
	owed = up && s.rec.held() && s.rec.Wanted == evcc.ModeNormal
	unknown = up && !s.rec.held() && s.rec.OriginUnknown
	now := c.deps.Now()
	if now.Before(s.retryAt) || (!s.unsaved && !owed && !unknown) {
		return false, false
	}
	s.retryAt = now.Add(s.backoff)
	s.backoff = min(2*s.backoff, evccRetryLongest)
	if s.unsaved {
		c.saveEVCCLocked()
	}
	return owed, unknown
}

// evccReconnected makes an owed normal due: the inverter is back.
func (c *Coordinator) evccReconnected() {
	c.evcc.mu.Lock()
	c.evcc.retrySoon(time.Time{})
	c.evcc.mu.Unlock()
}

// evccWatchdogMinTick / evccWatchdogMaxTick bound evccLoop's check interval,
// evccRetryFirst / evccRetryLongest the time between two attempts. Vars so tests
// can shorten them.
var (
	evccWatchdogMinTick = time.Second
	evccWatchdogMaxTick = 5 * time.Second
	evccRetryFirst      = 5 * time.Second
	evccRetryLongest    = time.Minute
)
