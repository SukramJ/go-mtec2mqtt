// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package diag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
	gomodbus "sukramj.dev/go-modbus"
	"sukramj.dev/go-modbus/protocol"
)

// CheckUnitProbe is the finding of the unit-id probe; its attribute
// "answering" lists the unit ids that answered.
const CheckUnitProbe = "unit-id-probe"

// ProbeUnits are the unit ids the probe tries besides MODBUS_SLAVE: the
// bridge's default 247, the other common 252 (README), 255, which the
// Espressif gateway of an Energybutler answered under in #68, and 1, the
// common Modbus default.
var ProbeUnits = []byte{247, 252, 255, 1}

// probeTimeoutCap bounds one candidate's wait, so a probe of five
// silent unit ids ends within half a minute.
const probeTimeoutCap = 3 * time.Second

// probePause separates two candidates: each runs on its own short
// connection, and the gateway gets a moment to drop the previous one.
const probePause = 300 * time.Millisecond

// Prober is the part of a Modbus client the probe uses.
type Prober interface {
	Connect(ctx context.Context) error
	ReadHoldingRegisters(ctx context.Context, address, count uint16) ([]uint16, error)
	Close() error
}

// Probe is one unit-id probe: which register it reads and how it dials.
type Probe struct {
	Host string
	Port int
	// Configured is MODBUS_SLAVE; it is tried first.
	Configured byte
	Timeout    time.Duration
	// Address and Count are the register to read: the serial number of the
	// STATIC group, which the bridge needs at start anyway.
	Address, Count uint16
	// Dial builds the client for one unit id; nil means a go-modbus
	// client on Host and Port.
	Dial func(unit byte) Prober
	// Pause is the wait between two candidates; zero means probePause.
	Pause time.Duration
}

// Run tries the configured unit id and then ProbeUnits, one at a time,
// each on its own short connection that reads the one register and
// closes again. It only reads. The caller holds the bridge's own
// connection closed meanwhile, so the gateway never sees two clients.
func (p Probe) Run(ctx context.Context) diagreport.Finding {
	units := []byte{p.Configured}
	for _, u := range ProbeUnits {
		if !slices.Contains(units, u) {
			units = append(units, u)
		}
	}
	timeout := min(p.Timeout, probeTimeoutCap)
	if timeout <= 0 {
		timeout = probeTimeoutCap
	}
	dial := p.Dial
	if dial == nil {
		dial = func(unit byte) Prober {
			return gomodbus.New(gomodbus.Config{Host: p.Host, Port: p.Port, UnitID: unit, Timeout: timeout})
		}
	}
	pause := p.Pause
	if pause == 0 {
		pause = probePause
	}
	f := diagreport.Finding{Check: CheckUnitProbe}
	var answering []string
	reached := false
	for i, u := range units {
		if i > 0 {
			select {
			case <-ctx.Done():
				f.Result, f.Detail = diagreport.FindingFail, "cancelled"
				return f
			case <-time.After(pause):
			}
		}
		res := probeOne(ctx, dial(u), timeout, p.Address, p.Count)
		f.Attrs = append(f.Attrs, diagreport.Attr{Key: "unit_id_" + strconv.Itoa(int(u)), Value: res})
		if res != "unreachable" {
			reached = true
		}
		if answers(res) {
			answering = append(answering, strconv.Itoa(int(u)))
		}
	}
	configured := strconv.Itoa(int(p.Configured))
	f.Attrs = append(f.Attrs, diagreport.Attr{Key: "answering", Value: strings.Join(answering, ",")})
	switch {
	case slices.Contains(answering, configured):
		f.Result, f.Detail = diagreport.FindingOK, "unit id "+configured+" (MODBUS_SLAVE) answers"
	case len(answering) > 0:
		f.Result = diagreport.FindingWarn
		f.Detail = "unit id " + strings.Join(answering, ", ") + " answers, MODBUS_SLAVE is " + configured
	case !reached:
		f.Result, f.Detail = diagreport.FindingFail, "no connection to the Modbus port"
	default:
		f.Result, f.Detail = diagreport.FindingFail, "no unit id answered"
	}
	return f
}

// answers reports whether a candidate's result shows a device behind the
// unit id: a value, or an exception the device itself raised (a gateway's
// 0x0A/0x0B say the target is not there).
func answers(res string) bool {
	return res == "answers" || (strings.HasPrefix(res, "exception") &&
		res != fmt.Sprintf("exception 0x%02x", protocol.ExceptionGatewayPathUnavailable) &&
		res != fmt.Sprintf("exception 0x%02x", protocol.ExceptionGatewayTargetFailed))
}

// probeOne reads one register under one unit id.
func probeOne(ctx context.Context, c Prober, timeout time.Duration, address, count uint16) string {
	defer func() { _ = c.Close() }()
	cctx, cancel := context.WithTimeout(ctx, 2*timeout)
	defer cancel()
	if err := c.Connect(cctx); err != nil {
		return "unreachable"
	}
	_, err := c.ReadHoldingRegisters(cctx, address, count)
	var exc *protocol.ExceptionError
	switch {
	case err == nil:
		return "answers"
	case errors.As(err, &exc):
		return fmt.Sprintf("exception 0x%02x", exc.ExceptionCode)
	case errors.Is(err, gomodbus.ErrUnitMismatch):
		return "unit-id mismatch"
	case isTimeout(err) || errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case isClosed(err):
		return "closed"
	default:
		return "error"
	}
}

// WantsProbe reports whether err is one the unit-id probe can explain:
// the inverter accepted the connection but no answer came under
// MODBUS_SLAVE (a timeout, a closed connection) or the answer carried
// another unit id.
func WantsProbe(err error) bool {
	return err != nil && (errors.Is(err, gomodbus.ErrUnitMismatch) || isTimeout(err) || isClosed(err))
}
