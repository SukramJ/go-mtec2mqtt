// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package config

import "strings"

// Default values applied when the YAML omits a field. Changing one changes
// the behaviour of every configuration that omits it.
const (
	// DefaultMQTTTopic is the instance name when MQTT_TOPIC is unset
	// (openccu-loom ADR 0083). Releases before 2.0.0 had no default and
	// required the key, so every existing installation configured a value
	// and keeps it.
	DefaultMQTTTopic = "mtec"

	// DefaultModbusSlave is the M-TEC inverter's Modbus unit id, applied
	// when MODBUS_SLAVE is absent. Before, an absent key left unit id 0 on
	// the wire, which behind a Modbus-TCP-to-serial gateway is the
	// broadcast address (Modbus Messaging on TCP/IP §4.4.1.2): no device
	// answers and every call times out.
	// An explicit 0 is kept.
	DefaultModbusSlave byte = 247

	// DefaultMQTTMaintenance and DefaultMQTTStatsInterval are the
	// mqtt-smarthome 2.0 §7 defaults: maintenance on, stats every 60 s.
	DefaultMQTTMaintenance   = true
	DefaultMQTTStatsInterval = 60

	DefaultMQTTLogin    = ""
	DefaultMQTTPassword = ""

	// DefaultMQTTTLS / DefaultMQTTTLSInsecure / DefaultMQTTTLSCA keep
	// existing plain-TCP deployments unchanged on upgrade: TLS is opt-in,
	// and even with TLS enabled, certificate verification stays on (against
	// the system roots) unless explicitly changed. All three already equal
	// their zero value, so applyDefaults does not assign them — the
	// constants exist to document the MQTT_TLS / MQTT_TLS_INSECURE /
	// MQTT_TLS_CA yaml keys' documented defaults.
	DefaultMQTTTLS         = false
	DefaultMQTTTLSInsecure = false
	DefaultMQTTTLSCA       = ""

	DefaultHASSEnable         = false
	DefaultHASSBaseTopic      = "homeassistant"
	DefaultHASSBirthGracetime = 15

	// DefaultHassUniqueIDIncludeSerial keeps existing installations
	// unchanged on upgrade: folding the inverter serial into HA
	// unique_ids is opt-in only, since flipping it on an existing install
	// orphans the previously discovered entities
	// (see Config.HassUniqueIDIncludeSerial). Already equal to the bool
	// zero value, so applyDefaults does not assign it — the constant
	// exists to document the HASS_UNIQUE_ID_INCLUDE_SERIAL yaml key's
	// documented default.
	DefaultHassUniqueIDIncludeSerial = false

	DefaultRefreshNow    = 10
	DefaultRefreshConfig = 30
	DefaultRefreshDay    = 300
	DefaultRefreshStatic = 3600
	DefaultRefreshTotal  = 300

	// DefaultWebBind binds the optional UI to localhost only. Operators
	// who want LAN access set WEB_BIND: 0.0.0.0:8080 explicitly.
	DefaultWebBind = "127.0.0.1:8080"

	// DefaultLanguage is the fallback UI / HA display language.
	DefaultLanguage = "en"

	// DefaultChargeActiveValue / DefaultDischargeActiveValue is the
	// amperage the charge/discharge "active" switch writes when first
	// switched on with no cached value.
	DefaultChargeActiveValue    = 50
	DefaultDischargeActiveValue = 50
)

// rawHasKey reports whether raw contains key. raw's keys are upper-case
// by the time it is called: [Load] canonicalises the file's keys
// ([canonicalKeys]) and the MTEC_* overrides ([applyEnvOverrides])
// before anything reads them, because yaml.v3 matches a mapping key
// against the yaml tag exactly (gopkg.in/yaml.v3 v3.0.1 decode.go:921),
// not case-insensitively. The lookup is therefore exact.
func rawHasKey(raw map[string]any, key string) bool {
	_, ok := raw[key]
	return ok
}

// applyDefaults fills in any field whose YAML+env round left it at its
// zero value with the documented default. For fields where the zero
// value is itself a legal, documented setting —
// MODBUS_SLAVE, MQTT_MAINTENANCE, MQTT_STATS_INTERVAL, HASS_BIRTH_GRACETIME, REFRESH_NOW/CONFIG/DAY/STATIC/TOTAL,
// CHARGE_ACTIVE_VALUE, DISCHARGE_ACTIVE_VALUE (see [Validate]) — key
// presence in raw, not the zero value, decides whether the default
// applies: an explicit 0 must survive so Validate can reject (or
// accept) it on its own merits, rather than being silently replaced by
// the default. raw is the merged file+env key set with upper-cased keys;
// presence is checked via [rawHasKey].
// Fields without a default — the mandatory connection parameters —
// are left at zero and caught by [Validate].
func applyDefaults(c *Config, raw map[string]any) {
	if !rawHasKey(raw, "MODBUS_SLAVE") {
		// 0 is a legal unit id (broadcast), so presence decides.
		c.ModbusSlave = DefaultModbusSlave
	}
	if c.MQTTTopic == "" {
		c.MQTTTopic = DefaultMQTTTopic
	}
	if !rawHasKey(raw, "MQTT_PORT") {
		// The scheme's IANA port: 8883 with MQTT_TLS, 1883 without. Only
		// when the key is absent — an explicit value, even a wrong one,
		// is the operator's and goes to Validate.
		c.MQTTPort = mqttDefaultPlainPort
		if c.MQTTTLS {
			c.MQTTPort = mqttDefaultTLSPort
		}
	}
	if !rawHasKey(raw, "MQTT_MAINTENANCE") {
		// false is the bool zero value and a legal setting, so presence
		// decides, like the integer keys below.
		c.MQTTMaintenance = DefaultMQTTMaintenance
	}
	if !rawHasKey(raw, "MQTT_STATS_INTERVAL") {
		// An explicit 0 switches the stats off and must survive.
		c.MQTTStatsInterval = DefaultMQTTStatsInterval
	}
	// Normalised, not merely defaulted. HASS_BASE_TOPIC is a topic PREFIX
	// and every consumer of it appends "/<something>", so a value written
	// "homeassistant/" produces a double slash in any spelling that does
	// not trim it. That bit once: go-hamqtt's BundleConfigTopic trimmed the
	// slash while this daemon's own birth subscription, then built as
	// "<base>/status", did not, so it subscribed "homeassistant//status"
	// and never heard a birth — silently, after EVERY Home Assistant
	// restart, until the daemon was restarted. The birth topic no longer
	// derives from the prefix at all (it is the runtime's BirthTopic,
	// homeassistant/status by default, since go-hamqtt v0.42.0), but every
	// discovery topic still does. Trimmed here, once, so there is nothing
	// left for a second spelling to disagree about.
	c.HASSBaseTopic = NormalizeHASSBaseTopic(c.HASSBaseTopic)
	// Compared byte for byte with what Home Assistant publishes; stray
	// spaces from YAML or an env var would never match. Empty stays empty:
	// the library's default applies.
	c.HASSBirthTopic = strings.TrimSpace(c.HASSBirthTopic)
	if !rawHasKey(raw, "HASS_BIRTH_GRACETIME") {
		// An explicit HASS_BIRTH_GRACETIME: 0 disables the startup
		// grace wait — only default when the key is truly absent.
		c.HASSBirthGracetime = DefaultHASSBirthGracetime
	}
	if !rawHasKey(raw, "REFRESH_NOW") {
		c.RefreshNow = DefaultRefreshNow
	}
	if !rawHasKey(raw, "REFRESH_CONFIG") {
		c.RefreshConfig = DefaultRefreshConfig
	}
	if !rawHasKey(raw, "REFRESH_DAY") {
		c.RefreshDay = DefaultRefreshDay
	}
	if !rawHasKey(raw, "REFRESH_STATIC") {
		c.RefreshStatic = DefaultRefreshStatic
	}
	if !rawHasKey(raw, "REFRESH_TOTAL") {
		c.RefreshTotal = DefaultRefreshTotal
	}
	if c.WebBind == "" {
		c.WebBind = DefaultWebBind
	}
	c.WebAllowedHosts = normalizeList(c.WebAllowedHosts)
	c.WebTrustedProxies = normalizeList(c.WebTrustedProxies)
	c.WebAllowedPeers = normalizeList(c.WebAllowedPeers)
	if c.Language == "" {
		c.Language = DefaultLanguage
	}
	if !rawHasKey(raw, "CHARGE_ACTIVE_VALUE") {
		c.ChargeActiveValue = DefaultChargeActiveValue
	}
	if !rawHasKey(raw, "DISCHARGE_ACTIVE_VALUE") {
		c.DischargeActiveValue = DefaultDischargeActiveValue
	}
}

// normalizeList trims every entry and drops the empty ones; an empty
// result is nil.
func normalizeList(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// NormalizeHASSBaseTopic trims a trailing slash off the Home Assistant
// discovery prefix and applies [DefaultHASSBaseTopic] to an empty value.
//
// Exported because the normalisation is the fix, not a formatting detail:
// HASS_BASE_TOPIC is a PREFIX and every consumer appends "/<something>" to
// it, so a value written "homeassistant/" produced a double slash in one
// spelling and not in another. go-hamqtt's BundleConfigTopic trims it; the
// daemon's own birth subscription, then built as "<base>/status", did not,
// so it subscribed "homeassistant//status" and never met Home Assistant's
// birth — after every Home Assistant restart the entities stayed gone
// until the daemon was restarted, silently in both logs. Since go-hamqtt
// v0.42.0 the birth topic is the runtime's BirthTopic and no longer built
// from the prefix; the discovery topics still are.
//
// Normalising at the boundary means there is nothing left for a second
// spelling downstream to disagree about.
func NormalizeHASSBaseTopic(s string) string {
	s = strings.TrimRight(s, "/")
	if s == "" {
		return DefaultHASSBaseTopic
	}
	return s
}
