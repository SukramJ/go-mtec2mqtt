// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

// Package registers models the M-TEC inverter's Modbus register catalog.
//
// A "register" here is either a real Modbus holding register (the YAML
// key is a numeric string like "10000") or a pseudo-register computed
// by the coordinator from other readings (the YAML key is a symbolic
// name like "consumption"). The two forms share the same metadata
// surface — group, unit, MQTT topic suffix, Home-Assistant hints —
// because they are published the same way over MQTT.
package registers

import "strconv"

// DataType enumerates the Modbus-side encodings the M-TEC inverter
// exposes. The string values are the YAML literals (case-sensitive).
type DataType string

// DataType values used by the registers.yaml catalog.
const (
	DataU16  DataType = "U16"
	DataS16  DataType = "S16"
	DataI16  DataType = "I16" // alias of S16 in the legacy YAML
	DataU32  DataType = "U32"
	DataS32  DataType = "S32"
	DataI32  DataType = "I32" // alias of S32
	DataBYTE DataType = "BYTE"
	DataBIT  DataType = "BIT"
	DataDAT  DataType = "DAT"
	DataSTR  DataType = "STR"
)

// Group enumerates the MQTT publication buckets. The string values are
// embedded in MQTT topic paths, so they must stay in sync with what
// downstream consumers (Home Assistant dashboards, evcc) expect.
//
// They are snake_case since 2.0.0 (mqtt-smarthome 2.0, openccu-loom ADR
// 0083: segments a project coins are snake_case).
type Group string

// Group values used by the registers.yaml catalog.
const (
	GroupBase     Group = "now_base"
	GroupGrid     Group = "now_grid"
	GroupInverter Group = "now_inverter"
	GroupBackup   Group = "now_backup"
	GroupBattery  Group = "now_battery"
	GroupPV       Group = "now_pv"
	GroupDay      Group = "day"
	GroupTotal    Group = "total"
	GroupConfig   Group = "config"
	GroupStatic   Group = "static"
)

// renamedGroups maps the hyphenated spelling releases before 2.0.0 used
// for six groups to the current one. A catalog that still uses it is
// refused by the loader with the rename to make: its registers would
// otherwise be polled by nobody.
var renamedGroups = map[Group]Group{
	"now-base":     GroupBase,
	"now-grid":     GroupGrid,
	"now-inverter": GroupInverter,
	"now-backup":   GroupBackup,
	"now-battery":  GroupBattery,
	"now-pv":       GroupPV,
}

// Register describes one entry from registers.yaml. The schema is
// permissive — most fields are optional and only meaningful for
// certain combinations of Type and Group.
type Register struct {
	// Key is the literal YAML key. For Modbus registers it is the
	// decimal address as a string (e.g. "10000"); for pseudo-registers
	// it is a symbolic name (e.g. "consumption").
	Key string `yaml:"-"`

	// Address is the parsed Modbus address; zero for pseudo-registers.
	// Check IsModbus to disambiguate.
	Address uint16 `yaml:"-"`

	// Name is the human-readable label used as the MQTT field name in
	// the coordinator. Mandatory in the legacy YAML. This is the
	// canonical English label and the language-independent fallback.
	Name string `yaml:"name"`

	// NameDE is the optional German label. Empty entries fall back to
	// Name. Only the friendly name is localised — MQTT suffixes,
	// entity_ids and unique_ids stay language-independent.
	NameDE string `yaml:"name_de"`

	// Length is the number of 16-bit Modbus registers this entry spans
	// (1 = single register, 2 = U32/S32/I32, N = STR/BYTE/BIT bundles).
	// Default 1 — applied in Load when missing.
	Length int `yaml:"length"`

	// Type selects the decoder; default U16 when empty.
	Type DataType `yaml:"type"`

	Unit  string `yaml:"unit"`
	Scale int    `yaml:"scale"`

	// Precision is the number of decimals a float value of this register
	// is rounded to on the wire; nil means [DefaultPrecision].
	Precision *int `yaml:"precision"`

	// Max is the highest value a write may set, in the register's unit; nil
	// means no limit but the one of the word and, for a percentage, 100.
	Max *float64 `yaml:"max"`

	// MQTT is the topic-tail suffix the value is published under.
	MQTT string `yaml:"mqtt"`

	Group Group `yaml:"group"`

	Writable bool `yaml:"writable"`

	// Home-Assistant auto-discovery hints. Empty when the register is
	// not exposed to HA. Their presence in the YAML toggles whether
	// the integration emits a discovery payload.
	HassComponentType string         `yaml:"hass_component_type"`
	HassDeviceClass   string         `yaml:"hass_device_class"`
	HassStateClass    string         `yaml:"hass_state_class"`
	HassValueTemplate string         `yaml:"hass_value_template"`
	HassValueItems    map[int]string `yaml:"hass_value_items"`
	// HassValueItemsDE is the optional German translation of the enum
	// labels. Codes missing here fall back to the English HassValueItems.
	HassValueItemsDE map[int]string `yaml:"hass_value_items_de"`
	HassPayloadOn    string         `yaml:"hass_payload_on"`
	HassPayloadOff   string         `yaml:"hass_payload_off"`
}

// DefaultPrecision is the number of decimals a float value is rounded to
// on the wire when its register states no precision.
const DefaultPrecision = 3

// maxPrecision bounds the precision field; float64 carries ~15 decimal
// digits.
const maxPrecision = 10

// Round rounds v to the register's precision ([DefaultPrecision] for a nil
// register or one without a precision field). It rounds through the
// decimal formatter, so the result is the number the decimal string
// spells, and a negative zero becomes 0.
func (r *Register) Round(v float64) float64 {
	p := DefaultPrecision
	if r != nil && r.Precision != nil {
		p = *r.Precision
	}
	out, err := strconv.ParseFloat(strconv.FormatFloat(v, 'f', p, 64), 64)
	if err != nil {
		return v // NaN/Inf render as text; keep the value as it is
	}
	if out == 0 {
		return 0
	}
	return out
}

// LocalizedName returns the register's friendly name in the given
// language ("de" → NameDE when set), falling back to the canonical
// English Name. Any unknown language yields Name.
func (r *Register) LocalizedName(lang string) string {
	if lang == "de" && r.NameDE != "" {
		return r.NameDE
	}
	return r.Name
}

// CodeForLabel reverse-maps a value-items label to its integer code,
// accepting either the English (HassValueItems) or the German
// (HassValueItemsDE) label. The write path uses this so a localised Home
// Assistant select option round-trips back to the device regardless of
// the configured language. Returns ok=false when no label matches.
func (r *Register) CodeForLabel(label string) (int, bool) {
	for code, l := range r.HassValueItems {
		if l == label {
			return code, true
		}
	}
	for code, l := range r.HassValueItemsDE {
		if l == label {
			return code, true
		}
	}
	return 0, false
}

// LocalizedValueItems returns the enum code→label map in the given
// language. For "de" each code prefers its German label and falls back
// to the English one per-code; any other language yields the English
// map unchanged. Returns nil when the register has no value items.
func (r *Register) LocalizedValueItems(lang string) map[int]string {
	if r.HassValueItems == nil {
		return nil
	}
	if lang != "de" || len(r.HassValueItemsDE) == 0 {
		return r.HassValueItems
	}
	out := make(map[int]string, len(r.HassValueItems))
	for code, en := range r.HassValueItems {
		if de, ok := r.HassValueItemsDE[code]; ok && de != "" {
			out[code] = de
			continue
		}
		out[code] = en
	}
	return out
}

// IsModbus reports whether the register represents a real Modbus
// holding register (true) or a calculated pseudo-register (false).
func (r *Register) IsModbus() bool { return r.Address != 0 || r.Key == "0" }

// HasHassHints reports whether the register carries enough HA-specific
// metadata to be published via Home Assistant auto-discovery.
//
// Any HA-related field present in the YAML opts the register in.
func (r *Register) HasHassHints() bool {
	return r.HassComponentType != "" ||
		r.HassDeviceClass != "" ||
		r.HassStateClass != "" ||
		r.HassValueTemplate != "" ||
		r.HassValueItems != nil ||
		r.HassPayloadOn != "" ||
		r.HassPayloadOff != ""
}

// Map is the parsed register catalog. Lookups by key and by Modbus
// address are O(1); All preserves the YAML order so callers that need
// deterministic iteration (HA discovery, debug dumps) get a stable
// sequence.
type Map struct {
	All    []*Register
	ByKey  map[string]*Register
	ByAddr map[uint16]*Register
	// Groups holds every distinct Group seen during Load, in
	// first-encounter order.
	Groups []Group
}

// ByGroup returns all registers belonging to the given group, in YAML
// order. Returns nil (not an empty slice) when no register matches.
func (m *Map) ByGroup(g Group) []*Register {
	var out []*Register
	for _, r := range m.All {
		if r.Group == g {
			out = append(out, r)
		}
	}
	return out
}

// FindByMQTT returns the register whose MQTT suffix matches name, or
// nil. Used by the coordinator's write path to translate an incoming
// `<name>/set/<serial>/<group>/<mqtt_key>` command back to a register.
func (m *Map) FindByMQTT(name string) *Register {
	for _, r := range m.All {
		if r.MQTT == name {
			return r
		}
	}
	return nil
}
