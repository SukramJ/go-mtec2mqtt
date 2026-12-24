// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

// Package diag is this bridge's part of the diagnostic reports
// (go-bridgeui diagreport): its codes and their guided steps, the
// classifier that reads a report's error into a code, the typed error data
// of a step, the attempts that become connection reports, the Modbus
// traffic a report shows, the unit-id probe, the environment every report
// carries, and where the reports are kept. notes/diagreport-facts.md names
// the signal behind every code.
package diag

import "github.com/SukramJ/go-bridgeui/diagreport"

// The codes of this bridge. A code once published keeps its meaning.
const (
	// CodeModbusUnreachable: no TCP connection to the inverter's Modbus
	// port (refused, no route, DNS, dial timeout), or the connection was
	// lost and is not back yet.
	CodeModbusUnreachable diagreport.Code = "modbus-unreachable"
	// CodeModbusTimeout: the connection stands, but the inverter did not
	// answer a request within MODBUS_TIMEOUT.
	CodeModbusTimeout diagreport.Code = "modbus-timeout"
	// CodeModbusUnitMismatch: the inverter answers under another unit id
	// than MODBUS_SLAVE (the response's unit id differs, or the unit-id
	// probe found another unit answering).
	CodeModbusUnitMismatch diagreport.Code = "modbus-unit-mismatch"
	// CodeModbusTIDMismatch: a response carried another request's
	// transaction id: a stale answer, typically of a second Modbus client
	// on the same gateway.
	CodeModbusTIDMismatch diagreport.Code = "modbus-tid-mismatch"
	// CodeModbusConnectionClosed: the inverter or its gateway closed the
	// connection in the middle of a request.
	CodeModbusConnectionClosed diagreport.Code = "modbus-connection-closed"
	// CodeModbusIllegalAddress: the inverter answered exception 0x02: a
	// register of the catalogue does not exist on this firmware.
	CodeModbusIllegalAddress diagreport.Code = "modbus-exception-illegal-address"
	// CodeModbusException: the inverter answered another Modbus
	// exception.
	CodeModbusException diagreport.Code = "modbus-exception"
	// CodeIdentityMissing: the STATIC read answered without a serial
	// number usable as a topic level.
	CodeIdentityMissing diagreport.Code = "inverter-identity-missing"
	// CodeCatalogMissing: registers.yaml was not found or not readable.
	CodeCatalogMissing diagreport.Code = "register-catalog-missing"
	// CodeCatalogInvalid: registers.yaml was found but does not load.
	CodeCatalogInvalid diagreport.Code = "register-catalog-invalid"
	// CodeValueUnmapped: a register's value has no entry in the
	// catalogue's value items: a catalogue gap.
	CodeValueUnmapped diagreport.Code = "value-unmapped"
	// CodeCommandTargetUnknown: a command names no writable register.
	CodeCommandTargetUnknown diagreport.Code = "command-target-unknown"
	// CodeCommandValueInvalid: a command's value is not one the register
	// takes.
	CodeCommandValueInvalid diagreport.Code = "command-value-invalid"
	// CodeWriteRefused: the inverter answered the write with a Modbus
	// exception.
	CodeWriteRefused diagreport.Code = "write-refused"
	// CodeCommandQueueFull: more commands arrived than the queue holds.
	CodeCommandQueueFull diagreport.Code = "command-queue-full"
)

// The guided step ids of this bridge's codes.
const (
	GuideCheckModbus    = "check-modbus-address"
	GuideWaitReconnect  = "wait-reconnect"
	GuideCheckUnitID    = "check-unit-id"
	GuideRaiseTimeout   = "raise-modbus-timeout"
	GuideSingleClient   = "single-modbus-client"
	GuideCheckDevice    = "check-inverter-device"
	GuidePlaceCatalog   = "place-registers-yaml"
	GuideRestoreCatalog = "restore-registers-yaml"
	GuideCheckCommand   = "check-command-register"
	GuideCheckValue     = "check-command-value"
	GuideCheckSetting   = "check-inverter-setting"
	GuideSlowAutomation = "slow-automation"
)

var (
	issue      = diagreport.Guide{ID: diagreport.GuideReportIssue, Text: "Open an issue with this report."}
	profile    = diagreport.Guide{ID: diagreport.GuideSendDeviceReport, Text: "Create a device profile (Diagnostics) and send it with the device-support form."}
	modbusAddr = diagreport.Guide{ID: GuideCheckModbus, Text: "Check MODBUS_IP and MODBUS_PORT (usually 502), that the inverter's dongle is on the network and reachable from the bridge, and the bridge's DNS."}
	reconnect  = diagreport.Guide{ID: GuideWaitReconnect, Text: "Wait: the bridge reconnects on its own; an inverter that restarts or a dongle that rejoins Wi-Fi answers again after a while."}
	unitID     = diagreport.Guide{ID: GuideCheckUnitID, Text: "Set MODBUS_SLAVE to the unit id the probe found answering (see the evidence); common values are 247, 252 and 255."}
	timeout    = diagreport.Guide{ID: GuideRaiseTimeout, Text: "Raise MODBUS_TIMEOUT and check the dongle's Wi-Fi signal; if the unit-id probe found another unit answering, set MODBUS_SLAVE to it."}
	single     = diagreport.Guide{ID: GuideSingleClient, Text: "Make sure no other program (a second bridge, evcc, a Modbus tool) talks Modbus to the inverter at the same time."}
	device     = diagreport.Guide{ID: GuideCheckDevice, Text: "The device at MODBUS_IP and MODBUS_SLAVE did not identify itself as an M-TEC Energybutler GEN3: check the address and the unit id."}
	placeCat   = diagreport.Guide{ID: GuidePlaceCatalog, Text: "Put registers.yaml next to the binary or pass --registers; the add-on and the container image ship it."}
	restoreCat = diagreport.Guide{ID: GuideRestoreCatalog, Text: "registers.yaml does not load: fix the entry named in the evidence or restore the file from the release."}
	cmdReg     = diagreport.Guide{ID: GuideCheckCommand, Text: "Check the command's topic: it must name a register that registers.yaml marks writable."}
	cmdValue   = diagreport.Guide{ID: GuideCheckValue, Text: "Send a value the register takes: a number in its range or one of its labels."}
	setting    = diagreport.Guide{ID: GuideCheckSetting, Text: "The inverter refused the value: check its range and whether the inverter accepts this setting in its current mode."}
	slowDown   = diagreport.Guide{ID: GuideSlowAutomation, Text: "Check automations that send many commands at once; the bridge writes them one at a time."}
)

// Catalog returns this bridge's codes; they extend the common catalog.
func Catalog() diagreport.Catalog {
	c := diagreport.Catalog{}
	for _, e := range []diagreport.Entry{
		{Code: CodeModbusUnreachable, Responsibility: diagreport.ResponsibilityEnvironment, Summary: "The inverter's Modbus port could not be reached.", Steps: []diagreport.Guide{modbusAddr, reconnect}},
		{Code: CodeModbusTimeout, Responsibility: diagreport.ResponsibilityDevice, Summary: "The inverter did not answer in time.", Steps: []diagreport.Guide{timeout, single}},
		{Code: CodeModbusUnitMismatch, Responsibility: diagreport.ResponsibilityUser, Summary: "The inverter answers under another Modbus unit id than MODBUS_SLAVE.", Steps: []diagreport.Guide{unitID}},
		{Code: CodeModbusTIDMismatch, Responsibility: diagreport.ResponsibilityEnvironment, Summary: "The inverter answered with another request's transaction id.", Steps: []diagreport.Guide{single, reconnect}},
		{Code: CodeModbusConnectionClosed, Responsibility: diagreport.ResponsibilityDevice, Summary: "The inverter closed the Modbus connection during a request.", Steps: []diagreport.Guide{single, unitID, reconnect}},
		{Code: CodeModbusIllegalAddress, Responsibility: diagreport.ResponsibilityBridge, Summary: "The inverter does not know a register of the catalogue (exception 0x02).", Steps: []diagreport.Guide{profile, issue}},
		{Code: CodeModbusException, Responsibility: diagreport.ResponsibilityDevice, Summary: "The inverter answered with a Modbus exception.", Steps: []diagreport.Guide{reconnect, issue}},
		{Code: CodeIdentityMissing, Responsibility: diagreport.ResponsibilityDevice, Summary: "The inverter did not report a usable serial number.", Steps: []diagreport.Guide{device, issue}},
		{Code: CodeCatalogMissing, Responsibility: diagreport.ResponsibilityUser, Summary: "The register catalogue registers.yaml was not found.", Steps: []diagreport.Guide{placeCat}},
		{Code: CodeCatalogInvalid, Responsibility: diagreport.ResponsibilityUser, Summary: "The register catalogue registers.yaml does not load.", Steps: []diagreport.Guide{restoreCat}},
		{Code: CodeValueUnmapped, Responsibility: diagreport.ResponsibilityBridge, Summary: "The inverter reports values the catalogue has no label for.", Steps: []diagreport.Guide{profile, issue}},
		{Code: CodeCommandTargetUnknown, Responsibility: diagreport.ResponsibilityUser, Summary: "The command names no writable register.", Steps: []diagreport.Guide{cmdReg}},
		{Code: CodeCommandValueInvalid, Responsibility: diagreport.ResponsibilityUser, Summary: "The command's value is not one the register takes.", Steps: []diagreport.Guide{cmdValue}},
		{Code: CodeWriteRefused, Responsibility: diagreport.ResponsibilityDevice, Summary: "The inverter refused the write.", Steps: []diagreport.Guide{setting, issue}},
		{Code: CodeCommandQueueFull, Responsibility: diagreport.ResponsibilityUser, Summary: "More commands arrived than the bridge can queue; some were dropped.", Steps: []diagreport.Guide{slowDown}},
	} {
		c[e.Code] = e
	}
	return c
}
