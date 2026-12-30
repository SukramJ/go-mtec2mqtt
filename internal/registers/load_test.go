// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package registers

import (
	"strings"
	"testing"
)

// Minimal YAML covering: numeric register, pseudo-register, defaults,
// hass hints, value-items map. Keeps the test independent from the
// real registers.yaml so refactors of the catalog don't break tests.
const sampleYAML = `
"consumption":
  name: Household consumption
  unit: W
  mqtt: consumption
  group: now_base
  hass_device_class: power
  hass_value_template: "{{ value | round(0) }}"

"10000":
  name: Inverter serial number
  length: 8
  type: STR
  mqtt: serial_no
  group: static

"10105":
  name: Inverter status
  length: 1
  type: U16
  mqtt: inverter_status
  group: now_base
  hass_device_class: enum
  hass_value_items:
    0: "wait for on-grid"
    1: "self-check"
    2: "on-grid"

"52000":
  name: Operation mode
  length: 1
  type: U16
  writable: true
  mqtt: mode
  group: config
`

func TestLoadParsesAllShapes(t *testing.T) {
	m, diag, err := parse(strings.NewReader(sampleYAML), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(diag) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diag)
	}
	if got := len(m.All); got != 4 {
		t.Fatalf("registers: got %d, want 4", got)
	}

	// Order must match YAML — coordinator + HA-discovery rely on it.
	wantKeys := []string{"consumption", "10000", "10105", "52000"}
	for i, w := range wantKeys {
		if m.All[i].Key != w {
			t.Errorf("All[%d].Key = %q, want %q", i, m.All[i].Key, w)
		}
	}

	// Pseudo-register has no address; lookup by address must miss.
	if r := m.ByKey["consumption"]; r == nil || r.Address != 0 || r.IsModbus() {
		t.Errorf("pseudo register misclassified: %+v", r)
	}
	// Modbus register: address parsed and indexed.
	r := m.ByAddr[10000]
	if r == nil || r.Type != DataSTR || r.Length != 8 || !r.IsModbus() {
		t.Errorf("unexpected register 10000: %+v", r)
	}
	// Defaults applied: length and scale fall back to 1.
	mode := m.ByAddr[52000]
	if mode == nil || mode.Length != 1 || mode.Scale != 1 || !mode.Writable {
		t.Errorf("unexpected mode register: %+v", mode)
	}
	// Value items parsed with int keys.
	status := m.ByAddr[10105]
	if got := status.HassValueItems[2]; got != "on-grid" {
		t.Errorf("HassValueItems[2] = %q, want \"on-grid\"", got)
	}
	if !status.HasHassHints() {
		t.Error("status should have hass hints")
	}

	// Groups recorded in first-encounter order.
	wantGroups := []Group{GroupBase, GroupStatic, GroupConfig}
	if len(m.Groups) != len(wantGroups) {
		t.Fatalf("Groups: got %v, want %v", m.Groups, wantGroups)
	}
	for i, g := range wantGroups {
		if m.Groups[i] != g {
			t.Errorf("Groups[%d] = %q, want %q", i, m.Groups[i], g)
		}
	}
}

func TestLoadSkipsEntriesWithoutName(t *testing.T) {
	const broken = `
"10100":
  length: 1
  type: U16
  group: now_base
"10101":
  name: Good register
  group: now_base
`
	m, diag, err := parse(strings.NewReader(broken), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.All) != 1 || m.All[0].Key != "10101" {
		t.Fatalf("expected only the named register, got %+v", m.All)
	}
	if len(diag) != 1 || !strings.Contains(diag[0], "10100") {
		t.Fatalf("expected diagnostic for 10100, got %v", diag)
	}
}

func TestByGroupAndFindByMQTT(t *testing.T) {
	m, _, err := parse(strings.NewReader(sampleYAML), "test")
	if err != nil {
		t.Fatal(err)
	}
	base := m.ByGroup(GroupBase)
	if len(base) != 2 {
		t.Fatalf("now_base group: got %d, want 2 (consumption + status)", len(base))
	}
	if r := m.FindByMQTT("mode"); r == nil || r.Address != 52000 {
		t.Errorf("FindByMQTT(\"mode\") = %+v, want register 52000", r)
	}
	if r := m.FindByMQTT("does-not-exist"); r != nil {
		t.Errorf("unknown lookup must return nil, got %+v", r)
	}
}

// TestLoadValidatesCatalogFields pins the load-time validation of
// length/scale/type: a bad entry must be skipped with a diagnostic
// instead of breaking its whole Modbus cluster (or spamming decode
// errors) at runtime.
func TestLoadValidatesCatalogFields(t *testing.T) {
	const broken = `
"31104":
  name: Fat-fingered length
  length: 1000
  group: day
"31105":
  name: Negative length
  length: -2
  group: day
"31106":
  name: Negative scale
  scale: -10
  group: day
"31107":
  name: Lowercase type
  type: u16
  group: day
"65530":
  name: Length past address space
  length: 8
  group: day
"31110":
  name: Healthy neighbour
  group: day
"pseudo-long":
  name: Pseudo registers skip the length check
  length: 200
  group: day
`
	m, diag, err := parse(strings.NewReader(broken), "test")
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"31110", "pseudo-long"}
	if len(m.All) != len(wantKeys) {
		t.Fatalf("kept registers: got %+v, want keys %v", m.All, wantKeys)
	}
	for i, w := range wantKeys {
		if m.All[i].Key != w {
			t.Errorf("All[%d].Key = %q, want %q", i, m.All[i].Key, w)
		}
	}
	if len(diag) != 5 {
		t.Fatalf("diagnostics: got %d (%v), want 5", len(diag), diag)
	}
	for i, key := range []string{"31104", "31105", "31106", "31107", "65530"} {
		if !strings.Contains(diag[i], key) || !strings.HasPrefix(diag[i], "skip ") {
			t.Errorf("diag[%d] = %q, want skip diagnostic for %q", i, diag[i], key)
		}
	}
}

// TestLoadRejectsMQTTUnsafeTopicSegments: wildcard characters in the
// mqtt/group fields (or the name fallback used as the topic key when
// mqtt is empty) would fail every publish client-side, so such entries
// are skipped. A '/' is legal MQTT and read paths work, so it only
// warns.
func TestLoadRejectsMQTTUnsafeTopicSegments(t *testing.T) {
	const broken = `
"20000":
  name: Wildcard in mqtt
  mqtt: bat+soc
  group: now_base
"20001":
  name: Wildcard in group
  mqtt: ok_key
  group: "now#base"
"20002":
  name: Fallback name + used as topic
  group: now_base
"20003":
  name: Hierarchical mqtt key
  mqtt: battery/soc
  group: now_base
"20004":
  name: Name with / but mqtt set
  mqtt: safe_key
  group: now_base
`
	m, diag, err := parse(strings.NewReader(broken), "test")
	if err != nil {
		t.Fatal(err)
	}
	// 20003 and 20004 are kept; the wildcard entries are skipped.
	if len(m.All) != 2 || m.All[0].Key != "20003" || m.All[1].Key != "20004" {
		t.Fatalf("kept registers: got %+v, want 20003 + 20004", m.All)
	}
	if len(diag) != 4 {
		t.Fatalf("diagnostics: got %d (%v), want 4", len(diag), diag)
	}
	for i, key := range []string{"20000", "20001", "20002"} {
		if !strings.HasPrefix(diag[i], "skip ") || !strings.Contains(diag[i], key) {
			t.Errorf("diag[%d] = %q, want skip diagnostic for %q", i, diag[i], key)
		}
	}
	// The slash case is warn-only: entry kept, diagnostic emitted.
	if strings.HasPrefix(diag[3], "skip ") || !strings.Contains(diag[3], "20003") {
		t.Errorf("diag[3] = %q, want warn-only diagnostic for 20003", diag[3])
	}
}

// TestLoadSkipsDuplicateKeys: yaml.Node decoding does not reject
// duplicate mapping keys, so the loader must — first definition wins
// consistently across All/ByKey/ByAddr (matching Clusterize).
func TestLoadSkipsDuplicateKeys(t *testing.T) {
	const dup = `
"10105":
  name: First definition
  scale: 10
  group: now_base
"10105":
  name: Second definition
  scale: 100
  group: now_base
`
	m, diag, err := parse(strings.NewReader(dup), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.All) != 1 {
		t.Fatalf("registers: got %d, want 1", len(m.All))
	}
	if r := m.ByKey["10105"]; r == nil || r.Scale != 10 {
		t.Errorf("ByKey kept %+v, want the first definition (scale 10)", r)
	}
	if r := m.ByAddr[10105]; r == nil || r.Scale != 10 {
		t.Errorf("ByAddr kept %+v, want the first definition (scale 10)", r)
	}
	if len(diag) != 1 || !strings.Contains(diag[0], "duplicate key") {
		t.Fatalf("expected duplicate-key diagnostic, got %v", diag)
	}
}

// TestLoadSkipsOutOfRangeNumericKeys: an all-digits key that overflows
// uint16 is a mistyped Modbus address, not a pseudo-register — it must
// be skipped with a diagnostic instead of becoming a never-polled
// entity that HA advertises forever.
func TestLoadSkipsOutOfRangeNumericKeys(t *testing.T) {
	const broken = `
"104430":
  name: Typoed address
  group: now_base
"consumption":
  name: Real pseudo register
  group: now_base
`
	m, diag, err := parse(strings.NewReader(broken), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.All) != 1 || m.All[0].Key != "consumption" {
		t.Fatalf("expected only the pseudo register, got %+v", m.All)
	}
	if len(diag) != 1 || !strings.Contains(diag[0], "104430") ||
		!strings.Contains(diag[0], "out of Modbus address range") {
		t.Fatalf("expected out-of-range diagnostic for 104430, got %v", diag)
	}
}

// TestLoadSkipsDuplicateMQTTKeys: two registers sharing an mqtt suffix
// collide on the HA unique_id and the write path — the later entry is
// skipped so a write can never land on the wrong holding register.
func TestLoadSkipsDuplicateMQTTKeys(t *testing.T) {
	const dup = `
"52000":
  name: Original writable register
  writable: true
  mqtt: mode
  group: config
"52001":
  name: Copy-pasted with unchanged mqtt
  writable: true
  mqtt: mode
  group: config
`
	m, diag, err := parse(strings.NewReader(dup), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.All) != 1 || m.All[0].Key != "52000" {
		t.Fatalf("expected only the first register, got %+v", m.All)
	}
	if r := m.FindByMQTT("mode"); r == nil || r.Address != 52000 {
		t.Errorf("FindByMQTT(\"mode\") = %+v, want register 52000", r)
	}
	if len(diag) != 1 || !strings.Contains(diag[0], "52001") ||
		!strings.Contains(diag[0], "duplicate mqtt key") {
		t.Fatalf("expected duplicate-mqtt diagnostic for 52001, got %v", diag)
	}
}

// TestLoadRejectsTypeLengthMismatch: the loader must reject entries
// whose declared word count cannot satisfy the decoder for that type.
// Such an entry would otherwise fail on every poll cycle, forever.
func TestLoadRejectsTypeLengthMismatch(t *testing.T) {
	const broken = `
"31200":
  name: U32 with default length
  type: U32
  group: total
"31201":
  name: S32 too short
  type: S32
  length: 1
  group: total
"31202":
  name: I32 too short
  type: I32
  length: 1
  group: total
"31203":
  name: DAT too short
  type: DAT
  length: 2
  group: static
"31204":
  name: BYTE with unsupported length
  type: BYTE
  length: 3
  group: static
"31205":
  name: BIT past 64 bits
  type: BIT
  length: 5
  group: now_base
"31210":
  name: Healthy BIT at the 64-bit limit
  type: BIT
  length: 4
  group: now_base
"31215":
  name: Healthy STR of arbitrary length
  type: STR
  length: 7
  group: static
"31220":
  name: Healthy U32
  type: U32
  length: 2
  group: total
`
	m, diag, err := parse(strings.NewReader(broken), "test")
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"31210", "31215", "31220"}
	if len(m.All) != len(wantKeys) {
		t.Fatalf("kept registers: got %+v, want keys %v", m.All, wantKeys)
	}
	for i, w := range wantKeys {
		if m.All[i].Key != w {
			t.Errorf("All[%d].Key = %q, want %q", i, m.All[i].Key, w)
		}
	}
	if len(diag) != 6 {
		t.Fatalf("diagnostics: got %d (%v), want 6", len(diag), diag)
	}
	for i, key := range []string{"31200", "31201", "31202", "31203", "31204", "31205"} {
		if !strings.HasPrefix(diag[i], "skip ") || !strings.Contains(diag[i], key) {
			t.Errorf("diag[%d] = %q, want skip diagnostic for %q", i, diag[i], key)
		}
	}
}

// TestLoadWarnsOnUnknownFields: yaml.Node decoding drops keys it cannot
// map without a word, so a `writeable:` typo would silently strip the
// write path off a config register. The entry stays usable, so this is
// a warning rather than a skip — but it must not be silent.
func TestLoadWarnsOnUnknownFields(t *testing.T) {
	const typo = `
"52000":
  name: Typoed writable flag
  writeable: true
  Scale: 10
  mqtt: mode
  group: config
"52001":
  name: Clean register
  writable: true
  mqtt: mode2
  group: config
`
	m, diag, err := parse(strings.NewReader(typo), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.All) != 2 {
		t.Fatalf("both registers must be kept, got %+v", m.All)
	}
	reg := m.ByAddr[52000]
	if reg.Writable {
		t.Error("the typoed field must not be applied")
	}
	if reg.Scale != 1 {
		t.Errorf("mis-cased 'Scale' must not be applied, got %d", reg.Scale)
	}
	if len(diag) != 2 {
		t.Fatalf("diagnostics: got %d (%v), want 2", len(diag), diag)
	}
	for i, field := range []string{"writeable", "Scale"} {
		if !strings.HasPrefix(diag[i], "keep ") || !strings.Contains(diag[i], field) ||
			!strings.Contains(diag[i], "52000") {
			t.Errorf("diag[%d] = %q, want keep diagnostic naming %q", i, diag[i], field)
		}
	}
}

// TestLoadRejectsExplicitZeroLengthAndScale: the loader defaults absent
// length/scale to 1, but an explicitly written 0 is a catalog bug — a
// scale of 0 would divide by zero — and must not be rescued silently.
func TestLoadRejectsExplicitZeroLengthAndScale(t *testing.T) {
	const broken = `
"31300":
  name: Explicit zero length
  length: 0
  group: day
"31301":
  name: Explicit zero scale
  scale: 0
  group: day
"zero-pseudo":
  name: Explicit zero length on a pseudo register
  length: 0
  group: day
"31310":
  name: Omitted length and scale
  group: day
`
	m, diag, err := parse(strings.NewReader(broken), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.All) != 1 || m.All[0].Key != "31310" {
		t.Fatalf("kept registers: got %+v, want only 31310", m.All)
	}
	if r := m.All[0]; r.Length != 1 || r.Scale != 1 {
		t.Errorf("omitted fields must still default to 1, got length=%d scale=%d",
			r.Length, r.Scale)
	}
	if len(diag) != 3 {
		t.Fatalf("diagnostics: got %d (%v), want 3", len(diag), diag)
	}
	for i, key := range []string{"31300", "31301", "zero-pseudo"} {
		if !strings.HasPrefix(diag[i], "skip ") || !strings.Contains(diag[i], key) {
			t.Errorf("diag[%d] = %q, want skip diagnostic for %q", i, diag[i], key)
		}
	}
}

// TestLoadSkipsDuplicateAddresses: "010105" and "10105" are distinct
// YAML keys that parse to the same Modbus address. ByAddr/Clusterize
// would keep the first, the mqtt-driven write path the last — so the
// poll and write paths could disagree about the same register.
func TestLoadSkipsDuplicateAddresses(t *testing.T) {
	const dup = `
"10105":
  name: Canonical spelling
  scale: 10
  mqtt: inverter_status
  group: now_base
"010105":
  name: Leading-zero spelling
  scale: 100
  mqtt: inverter_status_2
  group: now_base
`
	m, diag, err := parse(strings.NewReader(dup), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.All) != 1 || m.All[0].Key != "10105" {
		t.Fatalf("expected only the first definition, got %+v", m.All)
	}
	if r := m.ByAddr[10105]; r == nil || r.Scale != 10 {
		t.Errorf("ByAddr kept %+v, want the first definition (scale 10)", r)
	}
	if m.FindByMQTT("inverter_status_2") != nil {
		t.Error("the shadowed duplicate must not reach the write path")
	}
	if len(diag) != 1 || !strings.Contains(diag[0], "010105") ||
		!strings.Contains(diag[0], "duplicate Modbus address") {
		t.Fatalf("expected duplicate-address diagnostic for 010105, got %v", diag)
	}
}

// TestKnownRegisterFieldsMatchSchema is a canary for the reflection
// helper: if it ever returned an empty (or partial) set, every catalog
// field would be reported as unknown.
func TestKnownRegisterFieldsMatchSchema(t *testing.T) {
	for _, f := range []string{
		"name", "name_de", "length", "type", "unit", "scale", "mqtt", "group",
		"writable", "hass_component_type", "hass_device_class", "hass_state_class",
		"hass_value_template", "hass_value_items", "hass_value_items_de",
		"hass_payload_on", "hass_payload_off",
	} {
		if !knownRegisterFields[f] {
			t.Errorf("field %q missing from knownRegisterFields", f)
		}
	}
	// Loader-computed fields are tagged "-" and must stay unsettable.
	for _, f := range []string{"-", "Key", "Address", ""} {
		if knownRegisterFields[f] {
			t.Errorf("field %q must not be settable from YAML", f)
		}
	}
}

// Smoke-test against the real registers.yaml shipped with the repo:
// it must parse cleanly and contain at least the registers the
// coordinator references by address (serial number + grid power).
func TestLoadRealCatalog(t *testing.T) {
	m, diag, err := Load("../../registers.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The shipped catalog must pass every load-time validation — a
	// diagnostic here means either the catalog or the validator broke.
	if len(diag) != 0 {
		t.Errorf("unexpected diagnostics for shipped catalog: %v", diag)
	}
	if len(m.All) < 50 {
		t.Fatalf("suspiciously small catalog: %d entries", len(m.All))
	}
	for _, addr := range []uint16{10000 /* serial */, 11000 /* grid power */} {
		if _, ok := m.ByAddr[addr]; !ok {
			t.Errorf("expected register %d to be present in catalog", addr)
		}
	}
}

// TestCatalogTemperatureRegistersAreSigned pins the deliberate
// divergence from the MTECmqtt catalogue: battery temperatures are signed.
// Declared as U16 (as there), −0.5 °C would be published as
// 6553.1 °C — a value HA happily records as a temperature spike.
func TestCatalogTemperatureRegistersAreSigned(t *testing.T) {
	m, _, err := Load("../../registers.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []uint16{33003, 33009, 33011} {
		r := m.ByAddr[addr]
		if r == nil {
			t.Errorf("register %d missing from catalog", addr)
			continue
		}
		if r.Type != DataI16 {
			t.Errorf("register %d: type = %q, want %q", addr, r.Type, DataI16)
		}
		if r.Scale != 10 {
			t.Errorf("register %d: scale = %d, want 10", addr, r.Scale)
		}
		// 0xFFFB == −5 raw → −0.5 °C after scaling.
		v, decErr := Decode(r, []uint16{0xFFFB})
		if decErr != nil {
			t.Errorf("register %d: decode: %v", addr, decErr)
			continue
		}
		if f, ok := v.(float64); !ok || f != -0.5 {
			t.Errorf("register %d: got %v (%T), want -0.5 float64", addr, v, v)
		}
	}
}

// TestCatalogBitRegistersHaveNoEnumDeviceClass: BIT registers publish a
// comma-separated fault list, which HA's options-based `enum` device
// class cannot validate — they must stay plain text sensors while
// keeping their value-item labels. The integer enums keep theirs.
func TestCatalogBitRegistersHaveNoEnumDeviceClass(t *testing.T) {
	m, _, err := Load("../../registers.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []uint16{10112, 10114, 53509, 53511, 53513} {
		r := m.ByAddr[addr]
		if r == nil {
			t.Errorf("register %d missing from catalog", addr)
			continue
		}
		if r.Type != DataBIT {
			t.Errorf("register %d: type = %q, want %q", addr, r.Type, DataBIT)
		}
		if r.HassDeviceClass != "" {
			t.Errorf("register %d: hass_device_class = %q, want none",
				addr, r.HassDeviceClass)
		}
		// The label maps drive the fault-list conversion — losing them
		// would publish raw bit strings to HA.
		if len(r.HassValueItems) == 0 || len(r.HassValueItemsDE) == 0 {
			t.Errorf("register %d: value-item labels must be kept (en=%d de=%d)",
				addr, len(r.HassValueItems), len(r.HassValueItemsDE))
		}
		if !r.HasHassHints() {
			t.Errorf("register %d must still be advertised to Home Assistant", addr)
		}
	}
	for _, addr := range []uint16{10105, 30256, 33002} {
		if r := m.ByAddr[addr]; r == nil || r.HassDeviceClass != "enum" {
			t.Errorf("integer enum register %d must keep hass_device_class enum, got %+v",
				addr, r)
		}
	}
}

// Groups are snake_case since 2.0.0. A catalog that still uses the
// hyphenated spelling of an earlier release is refused, naming the rename.
func TestLoadRefusesThePre2GroupSpelling(t *testing.T) {
	_, _, err := LoadFromString(`
"11000":
  name: Grid power
  length: 2
  type: I32
  mqtt: grid_power
  group: now-base
`)
	if err == nil || !strings.Contains(err.Error(), `"now-base"`) || !strings.Contains(err.Error(), `"now_base"`) {
		t.Fatalf("err = %v, want a refusal naming now-base and now_base", err)
	}
	for _, g := range []Group{
		GroupBase, GroupGrid, GroupInverter, GroupBackup, GroupBattery, GroupPV,
		GroupDay, GroupTotal, GroupConfig, GroupStatic,
	} {
		if strings.Contains(string(g), "-") {
			t.Errorf("group %q is not snake_case", g)
		}
	}
}

// max limits what a write may set; an entry with a useless one is refused.
func TestMax(t *testing.T) {
	entry := func(v string) string {
		return "\"52601\":\n  name: Charge limit\n  type: U16\n  mqtt: charge_limit\n  group: config\n  max: " + v + "\n"
	}
	m, _, err := LoadFromString(entry("200"))
	if err != nil || m.ByKey["52601"].Max == nil || *m.ByKey["52601"].Max != 200 {
		t.Fatalf("max = %+v, %v", m, err)
	}
	for _, v := range []string{"0", "-5", ".nan", ".inf"} {
		m, diag, err := LoadFromString(entry(v))
		if err == nil && m.ByKey["52601"] != nil || err == nil && (len(diag) != 1 || !strings.Contains(diag[0], "max")) {
			t.Errorf("max %s kept: diag %v, err %v", v, diag, err)
		}
	}
}

// precision overrides the default rounding of a register's floats.
func TestPrecision(t *testing.T) {
	m, diag, err := LoadFromString(`
"33000":
  name: Battery SOC
  type: U16
  scale: 100
  mqtt: battery_soc
  group: now_base
  precision: 1
"33001":
  name: Bad
  type: U16
  mqtt: bad
  group: now_base
  precision: -1
`)
	if err != nil {
		t.Fatal(err)
	}
	if m.ByKey["33001"] != nil || len(diag) != 1 || !strings.Contains(diag[0], "precision") {
		t.Fatalf("negative precision kept: diag %v", diag)
	}
	soc := m.ByKey["33000"]
	for _, tc := range []struct {
		reg      *Register
		in, want float64
	}{
		{soc, 55.56, 55.6},
		{soc, 49.96, 50},
		{nil, 230.12345, 230.123},
		{nil, -0.0004, 0},
		{&Register{}, 1.23456, 1.235},
	} {
		if got := tc.reg.Round(tc.in); got != tc.want {
			t.Errorf("Round(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
