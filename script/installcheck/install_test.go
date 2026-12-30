// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

// Package installcheck_test runs the functions of install.sh without
// installing anything, and the add-on's run.sh without the add-on.
package installcheck_test

import (
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
)

// sourced runs commands in a bash that has read install.sh, with input as the
// answers typed into the wizard, and returns what they print on stdout.
func sourced(t *testing.T, input, commands string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the installer is for Linux")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	// Go keeps a test's result until a file the test itself looked at changes;
	// it does not see what bash reads.
	for _, file := range []string{"../install.sh", "../../config-template.yaml"} {
		if _, err := os.Stat(file); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), bash, "-c", ". ../install.sh; TTY=/dev/stdin\n"+commands)
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = append(os.Environ(), "PREFIX=/opt/d", "CONFIG_DIR=/etc/d", "SERVICE_NAME=d-service")
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v\n%s", err, errOut.String())
	}
	return out.String()
}

// TestAnswersReachTheDaemonAsTyped loads the file the wizard writes as the
// daemon does. A quote or a backslash in an answer must not break the file.
func TestAnswersReachTheDaemonAsTyped(t *testing.T) {
	for _, tc := range []struct{ name, ip, server string }{
		{"addresses", "192.0.2.7", "broker.local"},
		{"a leading quote", `"a\nb"c`, `b"c`},
		{"a comment sign", "a #b", `\`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := sourced(t, tc.ip+"\n"+tc.server+"\n", `
MODBUS_IP="$(prompt ip)"; MQTT_SERVER="$(prompt server)"; HASS_ENABLE=true
render_config ../../config-template.yaml`)
			cfg, err := config.Load(strings.NewReader(file), nil)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.ModbusIP != tc.ip || cfg.MQTTServer != tc.server || !cfg.HASSEnable {
				t.Errorf("MODBUS_IP %q, MQTT_SERVER %q, HASS_ENABLE %v; want %q, %q, true",
					cfg.ModbusIP, cfg.MQTTServer, cfg.HASSEnable, tc.ip, tc.server)
			}
		})
	}
}

// TestUnitRestartsAfterACleanExit: the MQTT restart command ends the daemon
// with exit 0, and the daemon accepts it only when told that it is started
// again.
func TestUnitRestartsAfterACleanExit(t *testing.T) {
	lines := strings.Split(sourced(t, "", "render_unit"), "\n")
	for _, want := range []string{"Restart=always", "Environment=MTEC_SUPERVISED=1"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the unit lacks %q", want)
		}
	}
}

// TestUnitHasAPlaceForTheReports: the service user has no home directory, so
// without a place of its own the diagnostic reports are lost at a restart.
func TestUnitHasAPlaceForTheReports(t *testing.T) {
	lines := strings.Split(sourced(t, "", "render_unit"), "\n")
	for _, want := range []string{
		"ExecStart=/opt/d/mtec2mqtt --config /etc/d/config.yaml --registers /opt/d/registers.yaml",
		"StateDirectory=d-service",
		"StateDirectoryMode=0700",
		"Environment=XDG_STATE_HOME=/var/lib/d-service",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("the unit lacks %q", want)
		}
	}
}
