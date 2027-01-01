// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/SukramJ/go-mtec2mqtt/internal/diag"
	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// This file answers two questions about the connection: is this the inverter
// the topics are keyed on, and does it answer.

// identity is what the STATIC group says about the inverter.
type identity struct{ serial, firmware, equipment string }

// ErrInverterReplaced ends Run: another inverter answers at the address. Every
// topic and the Home Assistant device are keyed on the serial number, so the
// bridge starts anew (the service manager does that) instead of publishing and
// commanding one inverter under the name of another.
var ErrInverterReplaced = errors.New("coordinator: another inverter answers at MODBUS_IP")

// readIdentity does one STATIC read.
func (c *Coordinator) readIdentity(ctx context.Context) (identity, error) {
	data, err := c.deps.Reader.ReadGroup(ctx, registers.GroupStatic)
	if err != nil {
		return identity{}, err
	}
	// Apply the same value processing so firmware/equipment land in
	// the same shape downstream consumers see.
	return identityFrom(processValues(c.deps.Catalog, data, c.deps.Cfg.Language))
}

// identityFrom takes the identity from the processed STATIC values.
func identityFrom(processed map[string]any) (identity, error) {
	var id identity
	id.serial, _ = processed["serial_no"].(string)
	id.firmware, _ = processed["firmware_version"].(string)
	id.equipment, _ = processed["equipment_info"].(string)
	if id.serial == "" {
		return id, fmt.Errorf("coordinator: STATIC read missing serial_no: %w", diag.ErrIdentity)
	}
	// The serial becomes a level of every MQTT topic; a corrupt read
	// (or a wrong device answering on the M-TEC register map) with a
	// '/', wildcard or control character in it would poison the topic
	// tree for the process lifetime. Reject it so the caller retries.
	if !isTopicSafe(id.serial) {
		return id, fmt.Errorf("coordinator: STATIC serial_no %q is not usable as an MQTT topic level: %w", id.serial, diag.ErrIdentity)
	}
	return id, nil
}

// setIdentity records what the inverter said it is.
func (c *Coordinator) setIdentity(id identity) {
	c.ident.Store(&id)
	c.noteIdentity(id.serial, id.firmware, id.equipment)
	if c.deps.Store != nil {
		c.deps.Store.SetStatic(id.serial, id.firmware, id.equipment, c.deps.Now())
	}
	c.deps.Logger.Info("coordinator.static_initialised",
		slog.String("serial", id.serial),
		slog.String("firmware", id.firmware),
		slog.String("equipment", id.equipment),
		slog.String("topic_base", c.loadTopicBase()))
}

// checkSerial compares id with the serial number the topics are keyed on.
func (c *Coordinator) checkSerial(id identity) error {
	if tp, ok := c.loadTopicParts(); ok && tp.serial != id.serial {
		return fmt.Errorf("%w: serial number %s, was %s", ErrInverterReplaced, id.serial, tp.serial)
	}
	return nil
}

// confirmInverter reads the serial number once per connection: an address may
// lead to another inverter now.
func (c *Coordinator) confirmInverter(ctx context.Context) error {
	id, err := c.readIdentity(ctx)
	if err != nil {
		return err
	}
	return c.checkSerial(id)
}

// noteConfirmed puts a connection into use.
func (c *Coordinator) noteConfirmed(ctx context.Context) {
	c.confirmed.Store(true)
	c.answering.Store(true)
	c.silent.Store(0)
	c.updateUpstream(ctx)
}

// followIdentity compares a STATIC poll with the identity and reports whether
// its values may be published. A firmware update changes the discovery
// document; another serial number ends Run.
func (c *Coordinator) followIdentity(processed map[string]any) bool {
	old := c.ident.Load()
	if _, ok := processed["serial_no"]; old == nil || !ok {
		return true
	}
	id, err := identityFrom(processed)
	if err != nil {
		c.deps.Logger.Warn("coordinator.static_ignored", slog.String("err", err.Error()))
		return false
	}
	if err := c.checkSerial(id); err != nil {
		select {
		case c.replaced <- err:
		default:
		}
		return false
	}
	// A partial read keeps what is known.
	if id.firmware == "" {
		id.firmware = old.firmware
	}
	if id.equipment == "" {
		id.equipment = old.equipment
	}
	if id != *old {
		c.setIdentity(id)
		c.wakeDiscovery()
	}
	return true
}

// silentReads is how many base reads in a row bring nothing, with no value from
// any other group between them, before the inverter counts as away: one group
// that fails says nothing about it. A missed answer closes the connection, which
// says it at once; this is for an inverter that refuses every read.
const silentReads = 3

// noteAnswer follows whether the inverter answers.
func (c *Coordinator) noteAnswer(group registers.Group, value bool, err error) {
	switch {
	case value:
		c.silent.Store(0)
		c.answering.Store(true)
	case err != nil && group == registers.GroupBase && c.silent.Add(1) >= silentReads:
		c.answering.Store(false)
	}
}

// linkReady reports whether the connection may be used: open, and to the
// inverter the topics are keyed on.
func (c *Coordinator) linkReady() bool {
	return c.confirmed.Load() && c.deps.Modbus.IsConnected()
}

// writeConfirmed runs write, one register write, on a connection to the
// inverter the topics are keyed on.
func (c *Coordinator) writeConfirmed(write func() error) error {
	c.linkMu.RLock()
	defer c.linkMu.RUnlock()
	if !c.linkReady() {
		return modbus.ErrNotConnected
	}
	return write()
}

// inverterUp reports whether the inverter answers and may be commanded.
func (c *Coordinator) inverterUp() bool {
	return c.linkReady() && c.answering.Load()
}

// armRelinked wakes every poll loop and makes the channel for the next time.
func (c *Coordinator) armRelinked() {
	next := make(chan struct{})
	if old := c.relinked.Swap(&next); old != nil {
		close(*old)
	}
}
