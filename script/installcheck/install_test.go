// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

// Package installcheck_test runs the functions of install.sh without
// installing anything, and the add-on's run.sh without the add-on.
package installcheck_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// installed runs install_release in a directory that holds what setup makes,
// with systemctl and install replaced: the service is up while the installed
// program is not the text "broken", and a file named bad cannot be copied. It
// returns whether the script succeeded and a listing of what is left.
func installed(t *testing.T, setup string) (ok bool, left map[string]string) {
	t.Helper()
	root := t.TempDir()
	const stubs = `
PREFIX="$ROOT/app"; CONFIG_DIR="$ROOT/etc"; SYSTEMD_UNIT="$ROOT/d.service"; CONFIG_FILE="$ROOT/config.yaml"; WORK="$ROOT/work"
sleep() { :; }
sync() { :; }
running() { [ "$(cat "$ROOT/state" 2>/dev/null)" = up ]; }
systemctl() {
	case "$1" in
		restart) if [ "$(cat "$PREFIX/mtec2mqtt")" = broken ]; then echo down; else echo up; fi > "$ROOT/state" ;;
		stop) echo down > "$ROOT/state" ;;
		is-active) running ;;
	esac
}
install() {
	local args=() dir=0
	while [ $# -gt 0 ]; do
		case "$1" in
			-d) dir=1; shift ;;
			-m|-o|-g) shift 2 ;;
			*) args+=("$1"); shift ;;
		esac
	done
	if [ "$dir" = 1 ]; then mkdir -p "${args[0]}"; return; fi
	[ "$(cat "${args[0]}")" != bad ] || { echo "No space left on device" >&2; return 1; }
	cp "${args[0]}" "${args[1]}"
}
mkdir "$WORK" "$ROOT/stage"
for f in mtec2mqtt mtec-util registers.yaml config-template.yaml README.md LICENSE changelog.md; do echo new > "$ROOT/stage/$f"; done
old() { mkdir "$PREFIX"; echo old > "$PREFIX/mtec2mqtt"; echo old > "$SYSTEMD_UNIT"; echo up > "$ROOT/state"; }
trap on_exit EXIT
`
	bash, err := exec.LookPath("bash")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("no bash")
	}
	if _, err := os.Stat("../install.sh"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), bash, "-c", ". ../install.sh\n"+stubs+setup+"\ninstall_release \"$ROOT/stage\"\n")
	cmd.Env = append(os.Environ(), "ROOT="+root, "SERVICE_NAME=d")
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	left = map[string]string{}
	entries, rerr := os.ReadDir(root)
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, e := range entries {
		file := filepath.Join(root, e.Name())
		if e.IsDir() {
			file = filepath.Join(file, "mtec2mqtt")
		}
		content, _ := os.ReadFile(file)
		name := regexp.MustCompile(`\d{14}$`).ReplaceAllStringFunc(e.Name(), func(s string) string {
			if strings.HasPrefix(s, "2020") {
				return s
			}
			return "NOW"
		})
		left[name] = strings.TrimSpace(string(content))
	}
	delete(left, "stage")
	return err == nil, left
}

// TestAnUpdateKeepsOneBackup: the version before is kept, older ones and
// nothing else are removed.
func TestAnUpdateKeepsOneBackup(t *testing.T) {
	ok, left := installed(t, `old; mkdir "$PREFIX.bak.20200101000000" "$PREFIX.bak.mine"`)
	if !ok {
		t.Error("the update failed")
	}
	if left["app"] != "new" || left["app.bak.NOW"] != "old" || left["state"] != "up" || left["d.service.bak"] != "old" {
		t.Errorf("left: %v", left)
	}
	if _, there := left["app.bak.20200101000000"]; there {
		t.Error("the backup of an earlier run is still there")
	}
	if _, there := left["app.bak.mine"]; !there {
		t.Error("a directory that is no backup of the installer was removed")
	}
}

// TestAFailedUpdateLeavesTheOldVersionRunning, whatever fails: the copy
// because the disk is full, or the new version because it does not start.
func TestAFailedUpdateLeavesTheOldVersionRunning(t *testing.T) {
	for name, setup := range map[string]string{
		"full disk":      `old; echo bad > "$ROOT/stage/README.md"`,
		"does not start": `old; echo broken > "$ROOT/stage/mtec2mqtt"`,
		"no swap":        `old; mv() { case "$1" in *.new) return 1;; *) command mv "$@";; esac; }`,
	} {
		t.Run(name, func(t *testing.T) {
			ok, left := installed(t, setup)
			if ok {
				t.Error("the script reports success")
			}
			want := map[string]string{"app": "old", "d.service": "old", "state": "up"}
			if name != "full disk" {
				want["d.service.bak"] = "old"
			}
			if !maps.Equal(left, want) {
				t.Errorf("left %v, want %v", left, want)
			}
		})
	}
}

// TestAFirstInstallationThatDoesNotStartStays: the user corrects the
// configuration and starts it.
func TestAFirstInstallationThatDoesNotStartStays(t *testing.T) {
	ok, left := installed(t, `echo broken > "$ROOT/stage/mtec2mqtt"`)
	if ok {
		t.Error("the script reports success")
	}
	if left["app"] != "broken" || left["d.service"] == "" {
		t.Errorf("left: %v", left)
	}
}

// TestAnUpdateKeepsAChangedList: the new version uses its own registers.yaml, and one
// the user changed is kept for good, where no later update removes it.
func TestAnUpdateKeepsAChangedList(t *testing.T) {
	// kept is the content of every list saved beside the configuration.
	const kept = `; for f in "$CONFIG_DIR"/*; do [ -f "$f" ] && cat "$f" >> "$ROOT/kept"; done; cat "$PREFIX/registers.yaml" > "$ROOT/used"`
	for name, tc := range map[string]struct{ setup, kept string }{
		"changed":              {`old; echo mine > "$PREFIX/registers.yaml"; echo old > "$PREFIX/registers.yaml.orig"`, "mine"},
		"not changed":          {`old; echo old > "$PREFIX/registers.yaml"; echo old > "$PREFIX/registers.yaml.orig"`, ""},
		"from before .orig":    {`old; echo mine > "$PREFIX/registers.yaml"`, "mine"},
		"saved already":        {`old; echo mine > "$PREFIX/registers.yaml"; mkdir "$CONFIG_DIR"; echo mine > "$CONFIG_DIR/registers.kept.1.yaml"`, "mine"},
		"no room for the copy": {`old; echo bad > "$PREFIX/registers.yaml"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ok, left := installed(t, tc.setup+"\ntrap 'on_exit_kept' EXIT\non_exit_kept() { local status=$?"+kept+"; (exit $status); on_exit; }")
			if ok != (name != "no room for the copy") {
				t.Errorf("the script's success: %v", ok)
			}
			used := "new"
			if !ok {
				used = "bad" // the version before, with its list
			}
			if left["kept"] != tc.kept || left["used"] != used {
				t.Errorf("kept %q and used %q, want %q and %q", left["kept"], left["used"], tc.kept, used)
			}
		})
	}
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

// TestTheDocumentedContainerComesBack: Docker starts a container again after a
// power cut only with a restart policy, and --rm deletes one that has ended.
func TestTheDocumentedContainerComesBack(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for line := range strings.Lines(string(readme)) {
		if !strings.Contains(line, "docker run") || !strings.Contains(line, " -d") {
			continue
		}
		found++
		if !strings.Contains(line, "--restart unless-stopped") || strings.Contains(line, "--rm") {
			t.Errorf("%q does not survive a power cut", strings.TrimSpace(line))
		}
	}
	if found == 0 {
		t.Error("README.md shows no docker run")
	}
}
