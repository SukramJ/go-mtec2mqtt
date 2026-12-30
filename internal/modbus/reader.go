// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package modbus

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// Reader pulls register data from a [*Client] through the lens of a
// [registers.Map]: clusters of nearby addresses get folded into single
// Modbus reads, and each response is sliced + decoded into the typed
// Go values the coordinator publishes over MQTT.
//
// The reader holds no mutable state of its own — it can be shared
// across goroutines, but the underlying client serialises every wire
// transaction anyway so concurrent calls just queue up.
type Reader struct {
	client  *Client
	catalog *registers.Map
}

// Reader-level errors. Wrap, do not compare with ==.
var (
	// ErrUnknownRegister is returned when the caller references a
	// register key (numeric address or MQTT name) that the catalog
	// does not define.
	ErrUnknownRegister = errors.New("modbus: unknown register")
	// ErrPseudoUnsupported is returned when the caller asks the
	// reader for a pseudo-register — those are computed by the
	// coordinator, not read from the device.
	ErrPseudoUnsupported = errors.New("modbus: pseudo-register cannot be read from device")
	// ErrNotWritable is returned by Write* when the target register
	// is not marked writable in the YAML catalog, so a value is never
	// pushed to a read-only address by accident.
	ErrNotWritable = errors.New("modbus: register is read-only")
	// ErrValueParse is returned when the string value passed to Write*
	// cannot be coerced into an integer Modbus value.
	ErrValueParse = errors.New("modbus: cannot parse value")
)

// NewReader constructs a Reader. The Client should already be connected
// — the Reader will not attempt to dial.
func NewReader(client *Client, catalog *registers.Map) *Reader {
	return &Reader{client: client, catalog: catalog}
}

// ReadGroup reads every Modbus register that belongs to group g and
// returns the decoded values keyed by their MQTT suffix (falling back
// to Register.Name when MQTT is empty).
//
// Partial results are returned even when some clusters or decodes
// fail; the error is the joined view of every per-cluster /
// per-register failure. Callers should treat the map and the error as
// independent signals: a non-nil error never invalidates the
// successfully populated entries.
func (r *Reader) ReadGroup(ctx context.Context, g registers.Group) (map[string]any, error) {
	members := r.catalog.ByGroup(g)
	if len(members) == 0 {
		return map[string]any{}, nil
	}
	clusters := registers.Clusterize(members)
	out := make(map[string]any, len(members))
	var errs []error

	for _, c := range clusters {
		raw, err := r.client.ReadHoldingRegisters(ctx, c.Start, c.Count)
		if err != nil {
			errs = append(errs,
				fmt.Errorf("cluster start=%d count=%d: %w", c.Start, c.Count, err))
			if ctx.Err() != nil {
				// The caller's context ended (go-modbus v0.3.0 reports
				// that as context.Canceled / DeadlineExceeded): every
				// remaining cluster would fail the same way.
				break
			}
			continue
		}
		decodeClusterInto(out, c, raw, &errs)
	}

	// Pseudo-registers in the group (e.g. "consumption") have no
	// Modbus address and therefore no entry here — the coordinator
	// computes them after the read. Don't emit a key for them so the
	// caller can distinguish "missing" from "zero".

	return out, errors.Join(errs...)
}

// decodeClusterInto fans a successful raw read out across the
// cluster's members and writes the decoded values into out. Decode
// errors per register are collected but do not abort the cluster.
func decodeClusterInto(out map[string]any, c registers.Cluster, raw []uint16, errs *[]error) {
	for _, m := range c.Members {
		length := m.Length
		if length <= 0 {
			length = 1
		}
		offset := int(m.Address) - int(c.Start)
		end := offset + length
		if offset < 0 || end > len(raw) {
			*errs = append(*errs,
				fmt.Errorf("register %d: offset %d+%d outside cluster (have %d words)",
					m.Address, offset, length, len(raw)))
			continue
		}
		v, err := registers.Decode(m, raw[offset:end])
		if err != nil {
			*errs = append(*errs, fmt.Errorf("register %d: decode: %w", m.Address, err))
			continue
		}
		out[outputKey(m)] = v
	}
}

// outputKey returns the map key the coordinator will see — MQTT
// suffix when set, register Name as the fallback.
func outputKey(r *registers.Register) string {
	if r.MQTT != "" {
		return r.MQTT
	}
	return r.Name
}

// ReadRegister reads a single register identified by its catalog key.
// The key is the YAML key — either a numeric Modbus address as a
// string (e.g. "10000") or a pseudo-register name (e.g.
// "consumption"). Pseudo-registers cannot be read from the device and
// return ErrPseudoUnsupported.
func (r *Reader) ReadRegister(ctx context.Context, key string) (any, error) {
	reg, ok := r.catalog.ByKey[key]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownRegister, key)
	}
	if !reg.IsModbus() {
		return nil, fmt.Errorf("%w: %q", ErrPseudoUnsupported, key)
	}
	length := reg.Length
	if length <= 0 {
		length = 1
	}
	raw, err := r.client.ReadHoldingRegisters(ctx, reg.Address, uint16(length))
	if err != nil {
		return nil, err
	}
	return registers.Decode(reg, raw)
}

// WriteRegisterByMQTT writes value to the register whose MQTT suffix
// matches name. The value goes through this coercion pipeline:
//
//  1. If the register has a value_items map and value matches one of
//     the human-readable labels, the corresponding integer code is
//     used instead (Home Assistant select widgets send the label).
//  2. Numeric value strings are parsed (int wins over float; the float
//     branch then truncates to an integer).
//  3. The configured Scale is applied as multiplication (the symmetric
//     inverse of the read-side division).
//  4. The final value is range-checked to fit in uint16 before being
//     handed to the wire.
//
// The payload is trimmed first: MQTT publishers routinely append a
// newline (`mosquitto_pub -f`, shell pipelines) or pad the value, and an
// untrimmed "30\n" would miss both the value_items lookup and the
// numeric parse. Mirrors the trimming in internal/coordinator.
//
// Returns ErrUnknownRegister, ErrNotWritable, or ErrValueParse for the
// well-defined failure modes; other errors come from the transport.
func (r *Reader) WriteRegisterByMQTT(ctx context.Context, name, value string) error {
	value = strings.TrimSpace(value)
	reg, err := r.writable(name)
	if err != nil {
		return err
	}

	// 1) value_items reverse lookup (HA select payload → modbus code).
	// Accept the English or the localised (German) label so a translated
	// select option round-trips regardless of the configured language.
	if code, ok := reg.CodeForLabel(value); ok {
		if code < 0 || code > 0xFFFF {
			return fmt.Errorf("%w: mqtt=%q value_items code %d out of uint16 range",
				ErrValueParse, name, code)
		}
		return r.client.WriteSingleRegister(ctx, reg.Address, uint16(code))
	}
	// Fall through — caller may have sent the numeric code directly.

	// 2/3) numeric parse + scale.
	raw, err := ParseWriteValue(value, reg.Scale)
	if err != nil {
		return fmt.Errorf("%w: mqtt=%q value=%q: %w", ErrValueParse, name, value, err)
	}
	return r.client.WriteSingleRegister(ctx, reg.Address, raw)
}

// WriteRawByMQTT writes raw, unscaled and unchecked, to the register whose
// MQTT suffix matches name. It is for a value the bridge itself knows to be
// one of the register's, such as one read from it earlier, which the
// catalogue need not list; never for a value from outside.
func (r *Reader) WriteRawByMQTT(ctx context.Context, name string, raw uint16) error {
	reg, err := r.writable(name)
	if err != nil {
		return err
	}
	return r.client.WriteSingleRegister(ctx, reg.Address, raw)
}

// writable finds the register a write by MQTT suffix goes to.
func (r *Reader) writable(name string) (*registers.Register, error) {
	reg := r.catalog.FindByMQTT(name)
	if reg == nil {
		return nil, fmt.Errorf("%w: mqtt=%q", ErrUnknownRegister, name)
	}
	if !reg.Writable {
		return nil, fmt.Errorf("%w: mqtt=%q (register %d)", ErrNotWritable, name, reg.Address)
	}
	if !reg.IsModbus() {
		return nil, fmt.Errorf("%w: mqtt=%q is a pseudo-register", ErrPseudoUnsupported, name)
	}
	return reg, nil
}

// ParseWriteValue coerces a write value: int wins over float, dots flip
// to float-parse, scale multiplies, final cast narrows to uint16.
// Exported so mtec-util's direct write branch applies the exact same
// coercion as the daemon write path.
func ParseWriteValue(s string, scale int) (uint16, error) {
	if scale < 1 {
		scale = 1
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		// Bound i before multiplying — i*scale can wrap around int64 and
		// land back inside [0, 0xFFFF], silently writing a bogus value.
		if i < 0 || i > 0xFFFF/int64(scale) {
			return 0, fmt.Errorf("value %d with scale %d out of uint16 range", i, scale)
		}
		return uint16(i * int64(scale)), nil //nolint:gosec // i bounded to [0, 0xFFFF/scale] above
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	scaled := f * float64(scale)
	// NaN compares false against both bounds and uint16(NaN) is
	// platform-defined (0 on amd64) — reject it explicitly.
	if math.IsNaN(scaled) || scaled < 0 || scaled > 0xFFFF {
		return 0, fmt.Errorf("scaled value %v out of uint16 range", scaled)
	}
	return uint16(scaled), nil
}
