// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeEnv is a deterministic [Env] for tests.
type fakeEnv struct{ vars map[string]string }

func (f fakeEnv) LookupEnv(k string) (string, bool) {
	v, ok := f.vars[k]
	return v, ok
}

func (f fakeEnv) Environ() []string {
	out := make([]string, 0, len(f.vars))
	for k, v := range f.vars {
		out = append(out, k+"="+v)
	}
	return out
}

// minimumYAML is the smallest valid config — every non-defaulted field
// gets a real value. Reused across happy-path tests.
const minimumYAML = `
MODBUS_IP: 192.168.0.10
MODBUS_PORT: 502
MODBUS_SLAVE: 247
MODBUS_TIMEOUT: 5
MQTT_SERVER: localhost
MQTT_PORT: 1883
MQTT_TOPIC: MTEC
`

func TestLoadHappyPathAppliesDefaults(t *testing.T) {
	c, err := Load(strings.NewReader(minimumYAML), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.RefreshNow != DefaultRefreshNow {
		t.Errorf("REFRESH_NOW default not applied: %d", c.RefreshNow)
	}
	if c.HASSBaseTopic != DefaultHASSBaseTopic {
		t.Errorf("HASS_BASE_TOPIC default not applied: %q", c.HASSBaseTopic)
	}
	if c.HASSBirthGracetime != DefaultHASSBirthGracetime {
		t.Errorf("HASS_BIRTH_GRACETIME default not applied: %d", c.HASSBirthGracetime)
	}
}

// Validate documents 0 as a legal value for HASS_BIRTH_GRACETIME, so an
// explicit 0 must not be replaced by the nonzero default — key presence,
// not the zero value, decides.
func TestLoadKeepsExplicitZeroGracetime(t *testing.T) {
	t.Run("yaml", func(t *testing.T) {
		yaml := minimumYAML + "HASS_BIRTH_GRACETIME: 0\n"
		c, err := Load(strings.NewReader(yaml), nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.HASSBirthGracetime != 0 {
			t.Errorf("explicit HASS_BIRTH_GRACETIME: 0 overwritten, got %d", c.HASSBirthGracetime)
		}
	})
	t.Run("env", func(t *testing.T) {
		env := fakeEnv{vars: map[string]string{
			"MTEC_HASS_BIRTH_GRACETIME": "0",
		}}
		c, err := Load(strings.NewReader(minimumYAML), env)
		if err != nil {
			t.Fatal(err)
		}
		if c.HASSBirthGracetime != 0 {
			t.Errorf("MTEC_HASS_BIRTH_GRACETIME=0 overwritten, got %d", c.HASSBirthGracetime)
		}
	})
}

// Reproduction for the zero-value/case-sensitivity findings: an
// explicit REFRESH_NOW: 0 (0 is out of Validate's 1..3600 range) must
// surface as a validation error, not be silently replaced by the
// nonzero default — regardless of the YAML key's case.
func TestLoadExplicitZeroRefreshNowIsValidationError(t *testing.T) {
	t.Run("uppercase key", func(t *testing.T) {
		yaml := minimumYAML + "REFRESH_NOW: 0\n"
		_, err := Load(strings.NewReader(yaml), nil)
		if _, ok := errors.AsType[*ValidationError](err); !ok {
			t.Fatalf("expected *ValidationError, got %T (%v)", err, err)
		}
		if !strings.Contains(err.Error(), "REFRESH_NOW") {
			t.Errorf("expected REFRESH_NOW in error, got %v", err)
		}
	})
	t.Run("lowercase key", func(t *testing.T) {
		// [Load] upper-cases every key before the decode, so
		// "refresh_now: 0" binds Config.RefreshNow just like
		// "REFRESH_NOW: 0" does (yaml.v3 itself matches keys
		// exactly, gopkg.in/yaml.v3 v3.0.1 decode.go:921), and the
		// explicit 0 must not be replaced by the default.
		yaml := minimumYAML + "refresh_now: 0\n"
		_, err := Load(strings.NewReader(yaml), nil)
		if _, ok := errors.AsType[*ValidationError](err); !ok {
			t.Fatalf("expected *ValidationError, got %T (%v)", err, err)
		}
		if !strings.Contains(err.Error(), "REFRESH_NOW") {
			t.Errorf("expected REFRESH_NOW in error, got %v", err)
		}
	})
}

// Reproduction for the zero-value finding on CHARGE_ACTIVE_VALUE /
// DISCHARGE_ACTIVE_VALUE: both require >= 1 (see validate.go), so an
// explicit 0 must surface as a validation error rather than being
// silently replaced by the default of 50.
func TestLoadExplicitZeroChargeActiveValueIsValidationError(t *testing.T) {
	yaml := minimumYAML + "CHARGE_ACTIVE_VALUE: 0\nDISCHARGE_ACTIVE_VALUE: 0\n"
	_, err := Load(strings.NewReader(yaml), nil)
	if _, ok := errors.AsType[*ValidationError](err); !ok {
		t.Fatalf("expected *ValidationError, got %T (%v)", err, err)
	}
	if !strings.Contains(err.Error(), "CHARGE_ACTIVE_VALUE") || !strings.Contains(err.Error(), "DISCHARGE_ACTIVE_VALUE") {
		t.Errorf("expected both CHARGE_ACTIVE_VALUE and DISCHARGE_ACTIVE_VALUE in error, got %v", err)
	}
}

func TestLoadAggregatesValidationErrors(t *testing.T) {
	bad := `
MODBUS_PORT: 99999
MODBUS_TIMEOUT: 0
MQTT_PORT: 0
MODBUS_FRAMER: nope
`
	_, err := Load(strings.NewReader(bad), nil)
	var v *ValidationError
	if !errors.As(err, &v) {
		t.Fatalf("expected *ValidationError, got %T (%v)", err, err)
	}
	// All four issues plus MODBUS_IP / MQTT_SERVER required.
	if len(v.Issues) < 4 {
		t.Fatalf("expected multiple aggregated issues, got %d: %v", len(v.Issues), v.Issues)
	}
}

// Over Modbus TCP the whole byte is a legal unit id (issue #68), so the
// serial cap of 247 must not refuse 255 — from YAML or from the add-on's
// MTEC_MODBUS_SLAVE. Beyond a byte is still refused.
func TestModbusSlaveAcceptsTheWholeUnitIDByte(t *testing.T) {
	c, err := Load(strings.NewReader(strings.Replace(minimumYAML, "MODBUS_SLAVE: 247", "MODBUS_SLAVE: 255", 1)), nil)
	if err != nil {
		t.Fatalf("MODBUS_SLAVE 255 refused: %v", err)
	}
	if c.ModbusSlave != 255 {
		t.Errorf("MODBUS_SLAVE: got %d, want 255", c.ModbusSlave)
	}
	c, err = Load(strings.NewReader(minimumYAML), fakeEnv{vars: map[string]string{"MTEC_MODBUS_SLAVE": "255"}})
	if err != nil {
		t.Fatalf("MTEC_MODBUS_SLAVE=255 refused: %v", err)
	}
	if c.ModbusSlave != 255 {
		t.Errorf("MTEC_MODBUS_SLAVE: got %d, want 255", c.ModbusSlave)
	}
	if _, err := Load(strings.NewReader(strings.Replace(minimumYAML, "MODBUS_SLAVE: 247", "MODBUS_SLAVE: 256", 1)), nil); err == nil {
		t.Error("MODBUS_SLAVE 256 accepted, want an error")
	}
}

func TestEnvOverrideCoercion(t *testing.T) {
	env := fakeEnv{vars: map[string]string{
		"MTEC_MODBUS_IP":     "10.0.0.5",
		"MTEC_MODBUS_PORT":   "5743",
		"MTEC_HASS_ENABLE":   "true",
		"MTEC_REFRESH_NOW":   "20",
		"MTEC_MQTT_PASSWORD": "s3cret!", // stays string
		"MTEC_DEVICE_NAME":   "Wohnzimmer",
		"UNRELATED_VAR":      "ignored",
		"MTEC_":              "empty key, ignored",
	}}
	c, err := Load(strings.NewReader(minimumYAML), env)
	if err != nil {
		t.Fatal(err)
	}
	if c.ModbusIP != "10.0.0.5" {
		t.Errorf("MTEC_MODBUS_IP override: %q", c.ModbusIP)
	}
	if c.ModbusPort != 5743 {
		t.Errorf("int coercion failed: %d", c.ModbusPort)
	}
	if !c.HASSEnable {
		t.Errorf("bool coercion failed")
	}
	if c.RefreshNow != 20 {
		t.Errorf("REFRESH_NOW override: %d", c.RefreshNow)
	}
	if c.MQTTPassword != "s3cret!" {
		t.Errorf("string preserved: %q", c.MQTTPassword)
	}
	if c.DeviceName != "Wohnzimmer" {
		t.Errorf("MTEC_DEVICE_NAME override: %q", c.DeviceName)
	}
}

// TestEnvOverrideStringFieldsNotCoerced pins down that the bool/int/
// float coercion ladder never touches values destined for string-typed
// Config fields: a password "007" must not become "7", "True" must not
// become "true", and a numeric-looking MQTT_TOPIC must not change the
// topic layout.
func TestEnvOverrideStringFieldsNotCoerced(t *testing.T) {
	env := fakeEnv{vars: map[string]string{
		"MTEC_MQTT_PASSWORD": "007",  // int-parseable, leading zeros
		"MTEC_MQTT_LOGIN":    "1e5",  // float-parseable
		"MTEC_MQTT_TOPIC":    "0055", // topic layout must stay verbatim
		"MTEC_WEB_USER":      "True", // bool-parseable, case-sensitive
		"MTEC_WEB_PASSWORD":  "false",
		"MTEC_DEVICE_NAME":   "1.50",
	}}
	c, err := Load(strings.NewReader(minimumYAML), env)
	if err != nil {
		t.Fatal(err)
	}
	if c.MQTTPassword != "007" {
		t.Errorf("MTEC_MQTT_PASSWORD mangled: %q", c.MQTTPassword)
	}
	if c.MQTTLogin != "1e5" {
		t.Errorf("MTEC_MQTT_LOGIN mangled: %q", c.MQTTLogin)
	}
	if c.MQTTTopic != "0055" {
		t.Errorf("MTEC_MQTT_TOPIC mangled: %q", c.MQTTTopic)
	}
	if c.WebUser != "True" {
		t.Errorf("MTEC_WEB_USER mangled: %q", c.WebUser)
	}
	if c.WebPassword != "false" {
		t.Errorf("MTEC_WEB_PASSWORD mangled: %q", c.WebPassword)
	}
	if c.DeviceName != "1.50" {
		t.Errorf("MTEC_DEVICE_NAME mangled: %q", c.DeviceName)
	}
}

// Reproduction: a stray-whitespace env value like
// `MTEC_MODBUS_PORT=" 502"` (e.g. from a systemd EnvironmentFile or a
// shell export) must still coerce to the int 502 instead of falling
// through to the string branch, which would only surface far later as
// a cryptic YAML type-mismatch error.
func TestEnvOverrideTrimsWhitespaceBeforeNumericCoercion(t *testing.T) {
	env := fakeEnv{vars: map[string]string{
		"MTEC_MODBUS_PORT": " 502",
		"MTEC_REFRESH_NOW": "\t20\n",
	}}
	c, err := Load(strings.NewReader(minimumYAML), env)
	if err != nil {
		t.Fatal(err)
	}
	if c.ModbusPort != 502 {
		t.Errorf("MTEC_MODBUS_PORT=\" 502\": got %d, want 502", c.ModbusPort)
	}
	if c.RefreshNow != 20 {
		t.Errorf("MTEC_REFRESH_NOW=\"\\t20\\n\": got %d, want 20", c.RefreshNow)
	}
}

// When an MTEC_* env override coerces to a value the target field
// cannot decode (e.g. a non-numeric value for an int field), the
// resulting error must name the applied MTEC_* keys so the operator
// does not have to guess which override broke the merge.
func TestLoadWrapsDecodeErrorWithAppliedEnvKeys(t *testing.T) {
	env := fakeEnv{vars: map[string]string{
		"MTEC_MODBUS_PORT": "not-a-number",
	}}
	_, err := Load(strings.NewReader(minimumYAML), env)
	if err == nil {
		t.Fatal("expected decode error")
	}
	if !strings.Contains(err.Error(), "MTEC_MODBUS_PORT") {
		t.Errorf("expected error to name MTEC_MODBUS_PORT, got %v", err)
	}
}

// HassUniqueIDIncludeSerial is the new opt-in contract field: defaults
// to false, and the generic MTEC_* env overlay must be able to flip
// it (bool coercion needs no bespoke code, but the field must exist
// with the right yaml tag for it to work at all).
func TestHassUniqueIDIncludeSerialDefaultsFalse(t *testing.T) {
	c, err := Load(strings.NewReader(minimumYAML), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.HassUniqueIDIncludeSerial {
		t.Error("HASS_UNIQUE_ID_INCLUDE_SERIAL should default to false")
	}
}

func TestHassUniqueIDIncludeSerialEnvOverride(t *testing.T) {
	env := fakeEnv{vars: map[string]string{
		"MTEC_HASS_UNIQUE_ID_INCLUDE_SERIAL": "true",
	}}
	c, err := Load(strings.NewReader(minimumYAML), env)
	if err != nil {
		t.Fatal(err)
	}
	if !c.HassUniqueIDIncludeSerial {
		t.Error("MTEC_HASS_UNIQUE_ID_INCLUDE_SERIAL=true override failed")
	}
}

func TestLocateFindsCWDFirst(t *testing.T) {
	dir := t.TempDir()
	// Drop a config.yaml into the temp CWD, then chdir there.
	target := filepath.Join(dir, ConfigFile)
	if err := os.WriteFile(target, []byte("dummy"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	env := fakeEnv{} // no XDG/APPDATA set
	got, ok := Locate(env)
	if !ok {
		t.Fatal("expected Locate hit")
	}
	if got != target {
		t.Errorf("got %q, want %q", got, target)
	}
}

func TestLocateFallsBackToXDGOrHome(t *testing.T) {
	dir := t.TempDir()
	xdg := filepath.Join(dir, "xdg")
	target := filepath.Join(xdg, AppDirName, ConfigFile)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("dummy"), 0o644); err != nil {
		t.Fatal(err)
	}
	// CWD does NOT contain a config.yaml — Locate must keep walking.
	t.Chdir(dir)

	// Locate consults APPDATA on Windows and XDG_CONFIG_HOME elsewhere,
	// so point the platform-appropriate variable at the same base dir.
	cfgHomeVar := "XDG_CONFIG_HOME"
	if runtime.GOOS == "windows" {
		cfgHomeVar = "APPDATA"
	}
	env := fakeEnv{vars: map[string]string{cfgHomeVar: xdg}}
	got, ok := Locate(env)
	if !ok {
		t.Fatal("expected Locate hit on XDG fallback")
	}
	if got != target {
		t.Errorf("got %q, want %q", got, target)
	}
}

func TestLocateMissReturnsFalse(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	// Point HOME at the empty temp dir too — otherwise the
	// ~/.config/<app dir>/config.yaml branches may hit a real
	// install on the developer's machine.
	t.Setenv("HOME", dir)
	env := fakeEnv{vars: map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(dir, "nope"),
	}}
	if _, ok := Locate(env); ok {
		t.Fatal("expected miss, got hit")
	}
}

// Smoke-test against the shipped config-template.yaml — it must load
// out of the box (every required field is set, MODBUS_IP is the
// 0.0.0.0 placeholder that passes the non-empty check).
func TestLoadTemplateValidates(t *testing.T) {
	f, err := os.Open("../../config-template.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := Load(f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.ModbusPort != 502 || c.MQTTPort != 1883 || c.MQTTTopic != DefaultMQTTTopic {
		t.Errorf("template values drifted: modbus=%d mqtt=%d topic=%q",
			c.ModbusPort, c.MQTTPort, c.MQTTTopic)
	}
	if !c.MQTTMaintenance || c.MQTTStatsInterval != DefaultMQTTStatsInterval {
		t.Errorf("template maintenance drifted: maintenance=%v stats=%d", c.MQTTMaintenance, c.MQTTStatsInterval)
	}
}

func TestMQTTBrokerURL(t *testing.T) {
	cases := []struct {
		name string
		tls  bool
		port int
		want string
	}{
		{"plain default port omitted", false, 1883, "tcp://localhost"},
		{"plain custom port appended", false, 1884, "tcp://localhost:1884"},
		{"tls default port omitted", true, 8883, "tls://localhost"},
		{"tls custom port appended", true, 8884, "tls://localhost:8884"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{MQTTServer: "localhost", MQTTPort: tc.port, MQTTTLS: tc.tls}
			if got := c.MQTTBrokerURL(); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestHASSBaseTopicIsNormalisedAtTheBoundary pins the fix for a defect
// that was silent in every log and that no fixture could reach, because
// every one of them hardcodes "homeassistant".
//
// HASS_BASE_TOPIC is a topic PREFIX and every consumer appends
// "/<something>" to it. go-hamqtt's BundleConfigTopic trims a trailing
// slash; this daemon's own "<base>/status" birth subscription (since
// go-hamqtt v0.42.0 the runtime's BirthTopic instead) did not, so an
// operator who wrote
// "homeassistant/" had the daemon subscribe "homeassistant//status" while
// Home Assistant announces its birth on "homeassistant/status". An empty
// MQTT topic level is legal and distinct, so the two never met — and the
// entities were gone after every Home Assistant restart until the daemon
// itself was restarted.
//
// Normalising here means there is nothing left for a second spelling
// downstream to disagree about.
func TestHASSBaseTopicIsNormalisedAtTheBoundary(t *testing.T) {
	t.Parallel()

	cases := []struct{ in, want string }{
		{"homeassistant", "homeassistant"},
		{"homeassistant/", "homeassistant"},
		{"ha/disc/", "ha/disc"},
		{"ha/disc//", "ha/disc"},
		{"", DefaultHASSBaseTopic},
		{"/", DefaultHASSBaseTopic},
	}
	for _, tc := range cases {
		if got := NormalizeHASSBaseTopic(tc.in); got != tc.want {
			t.Errorf("NormalizeHASSBaseTopic(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// And it is applied to what an operator's YAML actually carries, not
	// only exported for a caller who remembers to use it.
	cfg, err := Load(strings.NewReader(minimumYAML+"HASS_BASE_TOPIC: homeassistant/\n"), nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.HASSBaseTopic != "homeassistant" {
		t.Errorf("loaded HASS_BASE_TOPIC = %q, want homeassistant — the trailing slash "+
			"survives into every topic built from it", cfg.HASSBaseTopic)
	}
}

// MQTT_TOPIC gained a default in 2.0.0 (openccu-loom ADR 0083); every
// earlier release required it, so an existing config names a root and
// keeps it verbatim.
func TestMQTTTopicDefaultsToMtecAndKeepsAnExplicitValue(t *testing.T) {
	noTopic := strings.Replace(minimumYAML, "MQTT_TOPIC: MTEC\n", "", 1)
	c, err := Load(strings.NewReader(noTopic), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.MQTTTopic != DefaultMQTTTopic || DefaultMQTTTopic != "mtec" {
		t.Errorf("MQTT_TOPIC unset: got %q, want %q", c.MQTTTopic, "mtec")
	}
	c, err = Load(strings.NewReader(minimumYAML), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.MQTTTopic != "MTEC" {
		t.Errorf("explicit MQTT_TOPIC not kept verbatim: %q", c.MQTTTopic)
	}
}

// TestModbusSlaveDefaultsTo247AndKeepsAnExplicitValue: an absent
// MODBUS_SLAVE is the M-TEC unit id 247, not 0 — behind a serial gateway
// unit 0 is the broadcast address, which nothing answers (go-modbus
// decision 15, api-20). An explicit value, 0 included, is the operator's.
func TestModbusSlaveDefaultsTo247AndKeepsAnExplicitValue(t *testing.T) {
	noSlave := strings.Replace(minimumYAML, "MODBUS_SLAVE: 247\n", "", 1)
	c, err := Load(strings.NewReader(noSlave), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.ModbusSlave != DefaultModbusSlave || DefaultModbusSlave != 247 {
		t.Errorf("MODBUS_SLAVE unset: got %d, want 247", c.ModbusSlave)
	}
	for _, tc := range []struct {
		yaml string
		env  map[string]string
		want byte
	}{
		{yaml: noSlave + "MODBUS_SLAVE: 0\n", want: 0},
		{yaml: noSlave + "MODBUS_SLAVE: 252\n", want: 252},
		{yaml: noSlave, env: map[string]string{"MTEC_MODBUS_SLAVE": "255"}, want: 255},
		{yaml: noSlave, env: map[string]string{"MTEC_MODBUS_SLAVE": "0"}, want: 0},
	} {
		var env Env
		if tc.env != nil {
			env = fakeEnv{vars: tc.env}
		}
		c, err := Load(strings.NewReader(tc.yaml), env)
		if err != nil {
			t.Fatal(err)
		}
		if c.ModbusSlave != tc.want {
			t.Errorf("yaml %q env %v: MODBUS_SLAVE = %d, want %d", tc.yaml, tc.env, c.ModbusSlave, tc.want)
		}
	}
}

func TestMQTTTopicRefusesWhatCannotBePublished(t *testing.T) {
	noTopic := strings.Replace(minimumYAML, "MQTT_TOPIC: MTEC\n", "", 1)
	for _, bad := range []string{"mtec/#", "a+b", "$SYS", "home//mtec"} {
		_, err := Load(strings.NewReader(noTopic+"MQTT_TOPIC: \""+bad+"\"\n"), nil)
		var v *ValidationError
		if !errors.As(err, &v) {
			t.Errorf("MQTT_TOPIC %q: got %v, want a validation error", bad, err)
		}
	}
	// A multi-level root is kept: refusing it would break an installation
	// on upgrade.
	c, err := Load(strings.NewReader(noTopic+"MQTT_TOPIC: home/mtec\n"), nil)
	if err != nil {
		t.Fatalf("multi-level MQTT_TOPIC refused: %v", err)
	}
	if c.MQTTTopic != "home/mtec" {
		t.Errorf("multi-level MQTT_TOPIC: %q", c.MQTTTopic)
	}
}

func TestMaintenanceDefaultsAndExplicitValues(t *testing.T) {
	c, err := Load(strings.NewReader(minimumYAML), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !c.MQTTMaintenance || c.MQTTStatsInterval != 60 {
		t.Errorf("defaults: maintenance=%v stats=%d, want true/60", c.MQTTMaintenance, c.MQTTStatsInterval)
	}
	// File keys: an explicit false and an explicit 0 survive defaulting.
	c, err = Load(strings.NewReader(minimumYAML+"MQTT_MAINTENANCE: false\nMQTT_STATS_INTERVAL: 0\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.MQTTMaintenance || c.MQTTStatsInterval != 0 {
		t.Errorf("explicit: maintenance=%v stats=%d, want false/0", c.MQTTMaintenance, c.MQTTStatsInterval)
	}
	// Env overrides, the add-on's and Docker's only channel.
	env := fakeEnv{vars: map[string]string{
		"MTEC_MQTT_MAINTENANCE":    "false",
		"MTEC_MQTT_STATS_INTERVAL": "15",
	}}
	c, err = Load(strings.NewReader(minimumYAML), env)
	if err != nil {
		t.Fatal(err)
	}
	if c.MQTTMaintenance || c.MQTTStatsInterval != 15 {
		t.Errorf("env: maintenance=%v stats=%d, want false/15", c.MQTTMaintenance, c.MQTTStatsInterval)
	}
	if _, err := Load(strings.NewReader(minimumYAML+"MQTT_STATS_INTERVAL: -1\n"), nil); err == nil {
		t.Error("negative MQTT_STATS_INTERVAL accepted")
	}
}

// HASS_BIRTH_TOPIC is optional: unset it is empty (go-hamqtt's default,
// homeassistant/status, applies), set it is the trimmed value, and a
// value that is not an MQTT topic name is refused naming the key.
func TestHASSBirthTopic(t *testing.T) {
	c, err := Load(strings.NewReader(minimumYAML), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.HASSBirthTopic != "" {
		t.Errorf("unset: HASS_BIRTH_TOPIC = %q, want empty", c.HASSBirthTopic)
	}
	c, err = Load(strings.NewReader(minimumYAML+"HASS_BIRTH_TOPIC: \" ha/birth \"\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.HASSBirthTopic != "ha/birth" {
		t.Errorf("set: HASS_BIRTH_TOPIC = %q, want ha/birth", c.HASSBirthTopic)
	}
	c, err = Load(strings.NewReader(minimumYAML), fakeEnv{vars: map[string]string{"MTEC_HASS_BIRTH_TOPIC": "ha/birth"}})
	if err != nil {
		t.Fatal(err)
	}
	if c.HASSBirthTopic != "ha/birth" {
		t.Errorf("env: HASS_BIRTH_TOPIC = %q, want ha/birth", c.HASSBirthTopic)
	}
	for _, bad := range []string{"ha/#", "ha/+/status", "ha/\x00"} {
		_, err := Load(strings.NewReader(minimumYAML), fakeEnv{vars: map[string]string{"MTEC_HASS_BIRTH_TOPIC": bad}})
		if err == nil || !strings.Contains(err.Error(), "HASS_BIRTH_TOPIC") {
			t.Errorf("HASS_BIRTH_TOPIC %q: err = %v, want a refusal naming the key", bad, err)
		}
	}
}

// yaml.v3 matches a mapping key against the yaml tag exactly
// (gopkg.in/yaml.v3 v3.0.1 decode.go:921), so a lower- or mixed-case key
// must be canonicalised before the decode, or it is dropped while still
// counting as present for the defaults.
func TestLoadLowerCaseKeysAreBound(t *testing.T) {
	yaml := strings.Replace(minimumYAML, "MQTT_PORT: 1883\n", "mqtt_port: 8883\n", 1) +
		"refresh_now: 30\nRefresh_Config: 45\n"
	env := fakeEnv{vars: map[string]string{"MTEC_refresh_day": "120"}}
	c, err := Load(strings.NewReader(yaml), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.MQTTPort != 8883 || c.RefreshNow != 30 || c.RefreshConfig != 45 || c.RefreshDay != 120 {
		t.Errorf("lower-case keys dropped: mqtt_port=%d refresh_now=%d refresh_config=%d refresh_day=%d",
			c.MQTTPort, c.RefreshNow, c.RefreshConfig, c.RefreshDay)
	}
}

// A key given twice in different case is refused, naming the key:
// either value would be a guess.
func TestLoadDuplicateCaseKeyIsValidationError(t *testing.T) {
	_, err := Load(strings.NewReader(minimumYAML+"refresh_now: 30\nREFRESH_NOW: 20\n"), nil)
	if _, ok := errors.AsType[*ValidationError](err); !ok {
		t.Fatalf("expected *ValidationError, got %T (%v)", err, err)
	}
	if !strings.Contains(err.Error(), "REFRESH_NOW is set more than once") {
		t.Errorf("expected the duplicate key named, got %v", err)
	}
}
