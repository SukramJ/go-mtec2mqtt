// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package main

import (
	"bytes"
	"net"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"sukramj.dev/go-modbus/modbustest"

	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// isolate steers config.Locate at the empty temp dir so the test
// does not pick up the developer's real ~/.config/aiomtec2mqtt/config.yaml
// and dial the actual inverter. Call from every test that does NOT
// explicitly want a Modbus connection.
func isolate(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
}

// session runs the console on the shipped catalog with the given input
// lines and returns what it printed.
func session(t *testing.T, lines ...string) string {
	t.Helper()
	var out bytes.Buffer
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := run("", "../../registers.yaml", in, &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	return out.String()
}

func wantOutput(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, want := range parts {
		if !strings.Contains(body, want) {
			t.Errorf("output lacks %q\n----\n%s\n----", want, body)
		}
	}
}

// TestCatalogCommandsWorkOffline: the whole catalog and the view per group
// need no Modbus settings; the words and the former numbers select the same.
func TestCatalogCommandsWorkOffline(t *testing.T) {
	isolate(t)
	list := session(t, "list", "quit")
	wantOutput(t, list, "ADDRESS", "serial_no", "grid_power", "read/write")
	if got := session(t, "1", "x"); got != list {
		t.Error("1 and list differ")
	}
	groups := session(t, "groups", "quit")
	wantOutput(t, groups, "[static] ", "[now_base] ")
	if got := session(t, "2", "x"); got != groups {
		t.Error("2 and groups differ")
	}
}

// TestInverterCommandsWithoutSettings: without Modbus settings the commands
// that need the inverter say what is missing.
func TestInverterCommandsWithoutSettings(t *testing.T) {
	isolate(t)
	for _, line := range []string{"read all", "get 10000", "set 52601 5", "3", "4", "5"} {
		wantOutput(t, session(t, line, "quit"), "no Modbus settings were found")
	}
}

// closedTCPPort returns a TCP port on 127.0.0.1 that is not being
// listened on, so a subsequent Dial to it fails immediately with
// "connection refused" instead of blocking for the full Modbus
// timeout. Reserving then releasing a real listener keeps the port
// grab honest without hard-coding a number that might already be in
// use on the test host.
func closedTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve tcp port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("release tcp port: %v", err)
	}
	return port
}

// setEnvOnlyModbusConfig sets the minimal MTEC_* environment variables
// needed for config.Validate to accept a pure environment config (no
// config.yaml on disk anywhere in the search path) — mirrors what the
// HA add-on / an env-only `docker run` provides. host/port/timeout
// drive the Modbus side that mtec-util actually dials; the MQTT_*
// values only exist to satisfy Validate (mtec-util never touches MQTT).
func setEnvOnlyModbusConfig(t *testing.T, host string, port, timeoutSeconds int) {
	t.Helper()
	t.Setenv("MTEC_MODBUS_IP", host)
	t.Setenv("MTEC_MODBUS_PORT", strconv.Itoa(port))
	t.Setenv("MTEC_MODBUS_TIMEOUT", strconv.Itoa(timeoutSeconds))
	t.Setenv("MTEC_MQTT_SERVER", "localhost")
	t.Setenv("MTEC_MQTT_PORT", "1883")
	t.Setenv("MTEC_MQTT_TOPIC", "mtec")
}

// TestEnvOnlyConfigWithoutConfigFile pins the
// env-only fallback: when no config.yaml is
// found anywhere in the search path, mtec-util must fall back to a
// pure MTEC_*-environment config — like the daemon's loadConfig — and
// keep the commands that need the inverter. Only the catalog listing is
// exercised here, and it must not dial although usable Modbus settings
// exist.
func TestEnvOnlyConfigWithoutConfigFile(t *testing.T) {
	isolate(t)
	setEnvOnlyModbusConfig(t, "127.0.0.1", closedTCPPort(t), 2)

	body := session(t, "list", "quit")
	if !strings.Contains(body, "using MTEC_* environment variables only") {
		t.Errorf("expected env-only fallback notice\n----\n%s\n----", body)
	}
	if strings.Contains(body, "are not available") {
		t.Errorf("env-only config was not accepted\n----\n%s\n----", body)
	}
	if strings.Contains(body, "connecting to") {
		t.Errorf("the catalog listing must stay offline\n----\n%s\n----", body)
	}
}

// TestEnvOnlyConfigConnectsOnFirstRead pins the late connect: the Modbus
// dial must not happen until a command that needs it runs, and
// a one-line notice must appear right before it — MODBUS_TIMEOUT is
// configurable up to 600s, and a silent multi-minute pause looks like
// a hang otherwise. The reserved-then-released port guarantees a fast
// "connection refused" instead of a real timeout wait.
func TestEnvOnlyConfigConnectsOnFirstRead(t *testing.T) {
	isolate(t)
	port := closedTCPPort(t)
	setEnvOnlyModbusConfig(t, "127.0.0.1", port, 2)

	body := session(t, "get 11000", "quit")
	wantConnecting := "connecting to 127.0.0.1:" + strconv.Itoa(port) + " (timeout 2s)"
	if !strings.Contains(body, wantConnecting) {
		t.Errorf("expected connect notice %q\n----\n%s\n----", wantConnecting, body)
	}
	if !strings.Contains(body, "failed: modbus connect 127.0.0.1:"+strconv.Itoa(port)) {
		t.Errorf("expected the connect failure to be reported\n----\n%s\n----", body)
	}
	if strings.Contains(body, "are not available") {
		t.Errorf("env-only config was not accepted\n----\n%s\n----", body)
	}
}

// TestVersionFlagPrintsBannerAndExitsZero builds the mtec-util binary
// and runs it with --version. The daemon (cmd/mtec2mqtt) already has a
// --version flag that prints internal/version.String() and exits 0;
// mtec-util previously had none at all ("flag provided but not
// defined"). The flag is parsed straight off os.Args by the top-level
// flag package in main(), so it can only be exercised as a real
// subprocess rather than through the run() test seam.
func TestVersionFlagPrintsBannerAndExitsZero(t *testing.T) {
	// Windows' CreateProcess only resolves executables by their .exe
	// suffix; `go build -o` writes the file verbatim, so the suffix must
	// be part of the name or exec fails with "not found in %PATH%".
	name := "mtec-util-versiontest"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "--version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mtec-util --version: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "go-mtec2mqtt") {
		t.Errorf("expected version banner containing %q, got %q", "go-mtec2mqtt", out)
	}
}

func TestUnknownCommandGoesOn(t *testing.T) {
	isolate(t)
	wantOutput(t, session(t, "frobnicate", "groups", "quit"), `"frobnicate" is not a command`, "[static] ")
}

func TestEndOfInputEndsTheConsole(t *testing.T) {
	isolate(t)
	var out bytes.Buffer
	if err := run("", "../../registers.yaml", strings.NewReader(""), &out); err != nil {
		t.Fatalf("run: %v", err)
	}
}

// TestSetWritesOnlyAfterConfirmation: a write shows the old value beside the
// new one and reaches the inverter only on a yes; the answer to anything
// else, the end of the input included, is no.
func TestSetWritesOnlyAfterConfirmation(t *testing.T) {
	isolate(t)
	for _, tc := range []struct {
		name  string
		lines []string
		want  uint16
	}{
		{"yes", []string{"set 52601 30", "y"}, 300},
		{"asked for both", []string{"set", "52601", "30", "yes"}, 300},
		{"former number", []string{"5", "52601", "30", "y", "x"}, 300},
		{"no", []string{"set 52601 30", "n"}, 250},
		{"empty answer", []string{"set 52601 30", ""}, 250},
		{"end of input", []string{"set 52601 30"}, 250},
		{"no value", []string{"set 52601", "", "y"}, 250},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bank := modbustest.NewBank().Set(52601, 250)
			srv := modbustest.NewServer(t, bank.Handle)
			setEnvOnlyModbusConfig(t, srv.Host(), srv.Port(), 2)
			body := session(t, tc.lines...)
			if got, _ := bank.Get(52601); got != tc.want {
				t.Errorf("register = %d, want %d\n----\n%s\n----", got, tc.want, body)
			}
			if tc.name != "no value" {
				wantOutput(t, body, "change 25 A to 30 on the inverter?")
			}
		})
	}
}

// TestReadAndGet: a value comes with its address and unit; a register the
// inverter refuses is reported and does not end the console.
func TestReadAndGet(t *testing.T) {
	isolate(t)
	srv := modbustest.NewServer(t, modbustest.NewBank().Set(52601, 250).Set(52602, 0).Set(52603, 100).Handle)
	setEnvOnlyModbusConfig(t, srv.Host(), srv.Port(), 2)

	wantOutput(t, session(t, "get 52601", "4", "52601", "x"), "52601, Charge limit: 25 A")
	wantOutput(t, session(t, "get 11000", "list", "quit"), "failed: ", "ADDRESS")
	for _, lines := range [][]string{{"read config"}, {"read all"}, {"read", ""}, {"3", "", "x"}} {
		wantOutput(t, session(t, lines...), "[config]", "25 A", "incomplete:")
	}
	wantOutput(t, session(t, "read nothing", "get 1", "get consumption", "set 11000 1"),
		`no group "nothing"`, `no register "1"`, "is calculated by the daemon", "can only be read")
}

// TestDirectWriteValueRejectsPseudoRegister pins the guard on the
// direct (no MQTT suffix) write branch: a pseudo-register has Address 0,
// so an unguarded write would target a real Modbus register on the
// device. Reachable when an operator marks a pseudo-register writable
// in the operator-editable registers.yaml.
func TestDirectWriteValueRejectsPseudoRegister(t *testing.T) {
	reg := &registers.Register{
		Key:      "consumption",
		Name:     "Consumption",
		Writable: true, // operator-edited catalog
	}
	if _, err := directWriteValue(reg, "42"); err == nil {
		t.Fatal("expected pseudo-register write to be rejected")
	} else if !strings.Contains(err.Error(), "pseudo-register") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestDirectWriteValueAppliesScale pins the display/write round-trip:
// the writable listing shows the scale-divided decoded value, so
// re-entering the displayed value must be multiplied by Scale before
// hitting the wire — exactly like the daemon's WriteRegisterByMQTT path.
func TestDirectWriteValueAppliesScale(t *testing.T) {
	cases := []struct {
		name    string
		scale   int
		value   string
		want    uint16
		wantErr bool
	}{
		{"unscaled", 0, "42", 42, false},
		{"scaled int", 10, "25", 250, false},
		{"scaled float", 10, "23.5", 235, false},
		{"scaled out of range", 10, "6554", 0, true},
		{"garbage", 1, "not-a-number", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := &registers.Register{
				Key:      "52605",
				Address:  52605,
				Name:     "Experimental limit",
				Scale:    tc.scale,
				Writable: true,
			}
			got, err := directWriteValue(reg, tc.value)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("directWriteValue(%q) = %d, want error", tc.value, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("directWriteValue(%q): %v", tc.value, err)
			}
			if got != tc.want {
				t.Fatalf("directWriteValue(%q) = %d, want %d", tc.value, got, tc.want)
			}
		})
	}
}

func TestByAddressPutsCalculatedValuesLast(t *testing.T) {
	catalog, err := loadCatalog("../../registers.yaml")
	if err != nil {
		t.Fatal(err)
	}
	out := byAddress(catalog.All)
	// Find the boundary between modbus and pseudo registers.
	seenPseudo := false
	for _, r := range out {
		if r.IsModbus() {
			if seenPseudo {
				t.Fatal("modbus register appeared after a pseudo register — sort order broken")
			}
		} else {
			seenPseudo = true
		}
	}
	// And the addresses inside the modbus segment must be ascending.
	prev := -1
	for _, r := range out {
		if !r.IsModbus() {
			break
		}
		if int(r.Address) < prev {
			t.Fatalf("addresses not ascending: %d after %d", r.Address, prev)
		}
		prev = int(r.Address)
	}
}
