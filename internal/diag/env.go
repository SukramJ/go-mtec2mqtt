// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package diag

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/version"
)

// Repository is where issues about this bridge go.
const Repository = "SukramJ/go-mtec2mqtt"

// Subject is the inverter's name in the reports and in its log records
// ("subject" attribute): the coordinator and the Modbus client log under
// it, so a report about the inverter finds their records.
const Subject = "inverter"

// DataDir is the directory the bridge keeps its files in: MTEC_DATA_DIR (the
// add-on sets /data), else <XDG state directory>/mtec2mqtt. Empty when none
// can be found: everything then stays in memory.
func DataDir(getenv func(string) string) string {
	if d := getenv(config.EnvPrefix + "DATA_DIR"); d != "" {
		return d
	}
	if d := getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, config.AppDirName)
	}
	if home := getenv("HOME"); home != "" {
		return filepath.Join(home, ".local", "state", config.AppDirName)
	}
	return ""
}

// Dir is the directory the reports are kept in, <[DataDir]>/diagreports, or
// empty without one.
func Dir(getenv func(string) string) string {
	d := DataDir(getenv)
	if d == "" {
		return ""
	}
	return filepath.Join(d, "diagreports")
}

// Install names how the bridge runs: the Home Assistant add-on (the
// Supervisor sets SUPERVISOR_TOKEN), a container, or a plain binary.
func Install(getenv func(string) string, exists func(string) bool) string {
	switch {
	case getenv("SUPERVISOR_TOKEN") != "":
		return "addon"
	case exists("/.dockerenv") || exists("/run/.containerenv"):
		return "container"
	default:
		return "binary"
	}
}

// Bridge names this build for the reports.
func Bridge() diagreport.Bridge {
	return diagreport.Bridge{
		Name:       config.AppDirName,
		Version:    version.Version,
		Commit:     version.Commit,
		Install:    Install(os.Getenv, fileExists),
		Repository: Repository,
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Environment is the configuration as a report shows it: its shape and
// the switches that change behaviour, never a secret, an address or a
// name. cfg is read when a report begins; nil (no configuration yet)
// yields nothing but the uptime. registers is the catalogue's size once
// loaded.
func Environment(cfg func() *config.Config, registers func() int) func() []diagreport.Attr {
	start := time.Now()
	return func() []diagreport.Attr {
		out := make([]diagreport.Attr, 0, 32)
		out = append(out, diagreport.Attr{Key: "uptime", Value: time.Since(start).Round(time.Second).String()})
		if n := registers(); n > 0 {
			out = append(out, diagreport.Attr{Key: "registers", Value: strconv.Itoa(n)})
		}
		c := cfg()
		if c == nil {
			return out
		}
		b := strconv.FormatBool
		n := strconv.Itoa
		return append(out,
			diagreport.Attr{Key: "modbus_port", Value: n(c.ModbusPort)},
			diagreport.Attr{Key: "modbus_slave", Value: n(int(c.ModbusSlave))},
			diagreport.Attr{Key: "modbus_timeout", Value: c.ModbusTimeoutDuration().String()},
			diagreport.Attr{Key: "refresh_now", Value: c.RefreshNowDuration().String()},
			diagreport.Attr{Key: "refresh_config", Value: c.RefreshConfigDuration().String()},
			diagreport.Attr{Key: "refresh_day", Value: c.RefreshDayDuration().String()},
			diagreport.Attr{Key: "refresh_total", Value: c.RefreshTotalDuration().String()},
			diagreport.Attr{Key: "refresh_static", Value: c.RefreshStaticDuration().String()},
			diagreport.Attr{Key: "mqtt_tls", Value: b(c.MQTTTLS)},
			diagreport.Attr{Key: "mqtt_tls_ca", Value: b(c.MQTTTLSCA != "")},
			diagreport.Attr{Key: "mqtt_tls_insecure", Value: b(c.MQTTTLSInsecure)},
			diagreport.Attr{Key: "mqtt_login", Value: b(c.MQTTLogin != "")},
			diagreport.Attr{Key: "mqtt_maintenance", Value: b(c.MQTTMaintenance)},
			diagreport.Attr{Key: "hass_enable", Value: b(c.HASSEnable)},
			diagreport.Attr{Key: "hass_unique_id_include_serial", Value: b(c.HassUniqueIDIncludeSerial)},
			diagreport.Attr{Key: "device_name", Value: b(c.DeviceName != "")},
			diagreport.Attr{Key: "evcc_enable", Value: b(c.EVCCEnable)},
			diagreport.Attr{Key: "web_enable", Value: b(c.WebEnable)},
			diagreport.Attr{Key: "web_auth", Value: b(c.WebUser != "" || c.WebPassword != "")},
			diagreport.Attr{Key: "language", Value: c.Language},
			diagreport.Attr{Key: "debug", Value: b(c.Debug)},
		)
	}
}

// Secrets are the secret values of the running configuration the
// redactor must know: the passwords.
func Secrets(cfg *config.Config) []string {
	return NonEmpty([]string{cfg.MQTTPassword, cfg.WebPassword})
}

// SecretKeys are the attribute keys that carry a secret, beside the
// redactor's own list.
var SecretKeys = []string{"password", "mqtt_password", "web_password", "token", "secret"}

// Identifiers are the configuration's identifying values the public
// variant hashes in every report: the inverter's address, the broker, the
// accounts, the names of the device and the instance, who may open the
// page, and [MachineIdentifiers].
func Identifiers(cfg *config.Config) []string {
	ids := []string{cfg.ModbusIP, cfg.MQTTServer, cfg.MQTTLogin, cfg.WebUser, cfg.DeviceName, cfg.MQTTTopic}
	ids = slices.Concat(ids, cfg.WebAllowedHosts, cfg.WebTrustedProxies, cfg.WebAllowedPeers)
	return append(particular(ids), MachineIdentifiers()...)
}

// MachineIdentifiers are the names of the computer the bridge runs on: its
// host name, and the home directory with its user, which a path in the log
// may show. They are known before the configuration is.
func MachineIdentifiers() []string {
	var ids []string
	if host, err := os.Hostname(); err == nil {
		ids = append(ids, host)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "/" && home != "/root" {
		ids = append(ids, home, filepath.Base(home))
	}
	return particular(ids)
}

// commonNames are names any installation may have. They identify nobody,
// and hashing them would make the log's own words unreadable.
var commonNames = map[string]bool{
	"mtec": true, "mtec2mqtt": true, "aiomtec2mqtt": true, "inverter": true, "mqtt": true, "homeassistant": true,
	"localhost": true, "core-mosquitto": true, "nonroot": true,
}

// particular drops the empty and the common names.
func particular(names []string) []string {
	return slices.DeleteFunc(names, func(n string) bool {
		n = strings.ToLower(strings.TrimSpace(n))
		return n == "" || commonNames[n]
	})
}
