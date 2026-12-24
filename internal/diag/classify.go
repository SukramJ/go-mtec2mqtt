// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package diag

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"syscall"

	"github.com/SukramJ/go-bridgeui/diagreport"
	gomodbus "sukramj.dev/go-modbus"
	"sukramj.dev/go-modbus/protocol"
	"sukramj.dev/go-mqtt"
	mqttprotocol "sukramj.dev/go-mqtt/protocol"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
)

// The step names of the reports; Classify reads which one failed.
const (
	StepConfig  = "config"
	StepMQTTTLS = "mqtt-tls"
	StepCatalog = "catalog"
	StepMQTT    = "mqtt"
	// StepConnect is the first Modbus connect; StepReconnect the
	// watchdog's.
	StepConnect   = "connect"
	StepReconnect = "reconnect"
	// StepStatic is the STATIC read that learns the serial number.
	StepStatic = "static"
	// StepCommand is the one step of a command report.
	StepCommand = "command"
)

// The bridge's own error classes.
var (
	// ErrCatalogMissing: registers.yaml was not found or not readable.
	ErrCatalogMissing = errors.New("register catalogue not found")
	// ErrIdentity: the STATIC read returned no usable serial number.
	ErrIdentity = errors.New("inverter reported no usable serial number")
)

// Refusal is a command the bridge refused itself, named by its log event.
type Refusal struct{ Event string }

func (r *Refusal) Error() string { return "refused: " + r.Event }

// The refusal events (coordinator).
const (
	EventSetRejected    = "coordinator.set_rejected"
	EventWriteQueueFull = "coordinator.write_queue_full"
)

// Classify reads this bridge's failures into its codes and the common
// ones: the start by its failed step, a connection by its error and the
// unit-id probe, a command by its refusal or the inverter's answer, a
// device profile by its unmapped values.
func Classify(r *diagreport.Report, err error) (diagreport.Code, []string, bool) {
	if err == nil {
		if r.Kind == diagreport.KindDevice {
			return unmapped(r)
		}
		return "", nil, false
	}
	switch r.Kind {
	case diagreport.KindStartup:
		switch step := failedStep(r); step {
		case StepConfig:
			return diagreport.CodeConfigInvalid, configEvidence(err), true
		case StepMQTTTLS:
			return diagreport.CodeMQTTTLS, []string{err.Error()}, true
		case StepCatalog:
			if errors.Is(err, ErrCatalogMissing) {
				return CodeCatalogMissing, []string{err.Error()}, true
			}
			return CodeCatalogInvalid, []string{err.Error()}, true
		case StepMQTT:
			return mqttCode(err)
		case StepConnect, StepStatic:
			return ModbusCode(err, step, r.Findings)
		}
	case diagreport.KindConnection:
		return ModbusCode(err, failedStep(r), r.Findings)
	case diagreport.KindCommand:
		return commandCode(err)
	case diagreport.KindDiscovery, diagreport.KindDevice, diagreport.KindRecording:
		// The built-in rules'.
	}
	return "", nil, false
}

// unmapped classifies a device profile with values the catalogue has no
// label for.
func unmapped(r *diagreport.Report) (diagreport.Code, []string, bool) {
	if r.Device == nil || r.Device.Coverage[diagreport.CoverageUnknown] == 0 {
		return "", nil, false
	}
	var ev []string
	for i := range r.Device.Capabilities {
		c := &r.Device.Capabilities[i]
		if c.Coverage == diagreport.CoverageUnknown {
			ev = append(ev, c.Key+" "+c.Name+": "+c.Reason)
		}
	}
	return CodeValueUnmapped, ev, true
}

// ModbusCode classifies an error of the inverter's Modbus link. step is
// the failed step: a connect's every network failure is "unreachable",
// while on an open connection a timeout is the inverter's silence.
// findings may hold the unit-id probe, which turns a silence into the
// wrong unit id when another one answered.
func ModbusCode(err error, step string, findings []diagreport.Finding) (diagreport.Code, []string, bool) {
	ev := []string{err.Error()}
	if f, ok := otherUnit(findings); ok {
		return CodeModbusUnitMismatch, append([]string{f.Detail}, ev...), true
	}
	var exc *protocol.ExceptionError
	switch {
	case errors.Is(err, gomodbus.ErrInvalidConfig):
		return diagreport.CodeConfigInvalid, ev, true
	case errors.Is(err, ErrIdentity):
		return CodeIdentityMissing, ev, true
	case errors.Is(err, gomodbus.ErrUnitMismatch):
		return CodeModbusUnitMismatch, ev, true
	case errors.Is(err, gomodbus.ErrTIDMismatch):
		return CodeModbusTIDMismatch, ev, true
	case errors.As(err, &exc):
		if exc.ExceptionCode == protocol.ExceptionIllegalDataAddress {
			return CodeModbusIllegalAddress, ev, true
		}
		return CodeModbusException, ev, true
	case step == StepConnect || step == StepReconnect:
		if isNet(err) || isTimeout(err) || errors.Is(err, gomodbus.ErrNotConnected) {
			return CodeModbusUnreachable, ev, true
		}
	case errors.Is(err, gomodbus.ErrNotConnected):
		return CodeModbusUnreachable, ev, true
	case isTimeout(err):
		return CodeModbusTimeout, ev, true
	case isClosed(err):
		return CodeModbusConnectionClosed, ev, true
	case isNet(err):
		return CodeModbusUnreachable, ev, true
	}
	return "", nil, false
}

// otherUnit is the unit-id probe's finding when another unit id than
// MODBUS_SLAVE answered.
func otherUnit(findings []diagreport.Finding) (diagreport.Finding, bool) {
	for _, f := range findings {
		if f.Check == CheckUnitProbe && f.Result == diagreport.FindingWarn {
			return f, true
		}
	}
	return diagreport.Finding{}, false
}

// commandCode classifies a refused or failed command.
func commandCode(err error) (diagreport.Code, []string, bool) {
	ev := []string{err.Error()}
	if rf, ok := errors.AsType[*Refusal](err); ok {
		if rf.Event == EventWriteQueueFull {
			return CodeCommandQueueFull, []string{rf.Event}, true
		}
		return CodeCommandValueInvalid, []string{rf.Event}, true
	}
	var exc *protocol.ExceptionError
	switch {
	case errors.Is(err, modbus.ErrUnknownRegister), errors.Is(err, modbus.ErrNotWritable), errors.Is(err, modbus.ErrPseudoUnsupported):
		return CodeCommandTargetUnknown, ev, true
	case errors.Is(err, modbus.ErrValueParse):
		return CodeCommandValueInvalid, ev, true
	case errors.As(err, &exc):
		return CodeWriteRefused, ev, true
	}
	return ModbusCode(err, StepCommand, nil)
}

// failedStep names the last failed step of r, "" when none failed.
func failedStep(r *diagreport.Report) string {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if r.Steps[i].Result == diagreport.StepFailed {
			return r.Steps[i].Name
		}
	}
	return ""
}

// configEvidence is the validation's issues, one each.
func configEvidence(err error) []string {
	if ve, ok := errors.AsType[*config.ValidationError](err); ok {
		return slices.Clone(ve.Issues)
	}
	return []string{err.Error()}
}

func mqttCode(err error) (diagreport.Code, []string, bool) {
	if re, ok := errors.AsType[*mqtt.ReasonError](err); ok {
		ev := []string{"broker reason code 0x" + strconv.FormatUint(uint64(re.Code), 16) + " " + re.Code.String()}
		if re.Code == mqttprotocol.NotAuthorized || re.Code == mqttprotocol.BadUserNameOrPassword {
			return diagreport.CodeMQTTAuthRefused, ev, true
		}
		return diagreport.CodeInternal, ev, true
	}
	if isTLS(err) {
		return diagreport.CodeMQTTTLS, []string{err.Error()}, true
	}
	if isNet(err) || isTimeout(err) {
		return diagreport.CodeMQTTUnreachable, []string{err.Error()}, true
	}
	return "", nil, false
}

func isTLS(err error) bool {
	if errors.Is(err, mqtt.ErrInvalidCAFile) {
		return true
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return true
	}
	if _, ok := errors.AsType[tls.AlertError](err); ok {
		return true
	}
	_, ok := errors.AsType[tls.RecordHeaderError](err)
	return ok
}

func isNet(err error) bool {
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	_, ok := errors.AsType[*net.DNSError](err)
	return ok
}

// isTimeout: the inverter missed MODBUS_TIMEOUT (go-modbus keeps
// os.ErrDeadlineExceeded wrapped for its own deadline; a caller's context
// is reported as that context's error and is no timeout of the device).
func isTimeout(err error) bool {
	return errors.Is(err, os.ErrDeadlineExceeded)
}

// isClosed: the peer closed or reset the connection.
func isClosed(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, net.ErrClosed)
}

// Describe adds the typed fields of this bridge's errors to a step's
// error: the Modbus exception, the broker's reason code, the refusal
// event, the sentinel, the network operation.
func Describe(err error) *diagreport.StepError {
	var exc *protocol.ExceptionError
	if errors.As(err, &exc) {
		return &diagreport.StepError{
			Class: "ExceptionError", Status: fmt.Sprintf("exception 0x%02x", exc.ExceptionCode),
			Code: fmt.Sprintf("fc 0x%02x", exc.Function), Message: err.Error(),
		}
	}
	if re, ok := errors.AsType[*mqtt.ReasonError](err); ok {
		return &diagreport.StepError{
			Class: "ReasonError", Status: fmt.Sprintf("0x%02x %s", byte(re.Code), re.Code), Code: re.Packet, Message: err.Error(),
		}
	}
	if rf, ok := errors.AsType[*Refusal](err); ok {
		return &diagreport.StepError{Class: "Refusal", Code: rf.Event, Message: err.Error()}
	}
	for _, s := range []struct {
		err   error
		class string
	}{
		{gomodbus.ErrUnitMismatch, "ErrUnitMismatch"},
		{gomodbus.ErrTIDMismatch, "ErrTIDMismatch"},
		{gomodbus.ErrNotConnected, "ErrNotConnected"},
		{gomodbus.ErrCountMismatch, "ErrCountMismatch"},
		{gomodbus.ErrEchoMismatch, "ErrEchoMismatch"},
		{gomodbus.ErrInvalidConfig, "ErrInvalidConfig"},
		{modbus.ErrUnknownRegister, "ErrUnknownRegister"},
		{modbus.ErrNotWritable, "ErrNotWritable"},
		{modbus.ErrValueParse, "ErrValueParse"},
		{modbus.ErrPseudoUnsupported, "ErrPseudoUnsupported"},
		{ErrCatalogMissing, "ErrCatalogMissing"},
		{ErrIdentity, "ErrIdentity"},
		{os.ErrDeadlineExceeded, "timeout"},
	} {
		if errors.Is(err, s.err) {
			return &diagreport.StepError{Class: s.class, Message: err.Error()}
		}
	}
	if oe, ok := errors.AsType[*net.OpError](err); ok {
		return &diagreport.StepError{Class: "net.OpError", Code: oe.Op, Message: err.Error()}
	}
	return nil
}
