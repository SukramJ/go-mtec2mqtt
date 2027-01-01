// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package installcheck_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestAddonWebAccess runs run.sh with the add-on's functions replaced: the
// page serves Ingress only, until a password is set.
func TestAddonWebAccess(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	// Go keeps a test's result until a file the test itself looked at changes.
	if _, err := os.Stat("../run.sh"); err != nil {
		t.Fatal(err)
	}
	const stub = `
bashio::config() { local v="opt_$1"; printf '%s' "${!v-}"; }
bashio::config.has_value() { local v="opt_$1"; [ -n "${!v-}" ]; }
bashio::config.true() { local v="opt_$1"; [ "${!v-}" = "true" ]; }
bashio::services.available() { true; }
bashio::services() { case "$2" in host) printf broker ;; port) printf 1883 ;; esac; }
bashio::log.info() { :; }
bashio::log.warning() { :; }
exec() {
  printf 'proxies=%s peers=%s user=%s password=%s' "$MTEC_WEB_TRUSTED_PROXIES" \
    "${MTEC_WEB_ALLOWED_PEERS-unset}" "${MTEC_WEB_USER-unset}" "${MTEC_WEB_PASSWORD-unset}"
  exit 0
}
. ../run.sh
`
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"nothing set", nil, "proxies=172.30.32.2/32 peers=172.30.32.2/32 user=unset password=unset"},
		{"both", []string{"opt_web_user=u", "opt_web_password=p"}, "proxies=172.30.32.2/32 peers=unset user=u password=p"},
		{"user only", []string{"opt_web_user=u"}, "proxies=172.30.32.2/32 peers=172.30.32.2/32 user=u password=unset"},
		{"password only", []string{"opt_web_password=p"}, "proxies=172.30.32.2/32 peers=unset user=unset password=p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), bash, "-c", stub)
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, tc.env...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("run.sh: %v\n%s", err, out)
			}
			if string(out) != tc.want {
				t.Errorf("got  %s\nwant %s", out, tc.want)
			}
		})
	}
}

// TestAddonOptionsReachTheDaemon: the Supervisor drops an option the schema
// lacks, and run.sh one it does not read, both without a word.
func TestAddonOptionsReachTheDaemon(t *testing.T) {
	manifest, err := os.ReadFile("../../addon/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var addon struct {
		Schema map[string]string `yaml:"schema"`
	}
	if err := yaml.Unmarshal(manifest, &addon); err != nil {
		t.Fatal(err)
	}
	if addon.Schema["web_user"] != "str?" || addon.Schema["web_password"] != "password?" {
		t.Errorf("web_user %q, web_password %q; want optional", addon.Schema["web_user"], addon.Schema["web_password"])
	}
	script, err := os.ReadFile("../run.sh")
	if err != nil {
		t.Fatal(err)
	}
	for option := range addon.Schema {
		if !strings.Contains(string(script), "'"+option+"'") {
			t.Errorf("run.sh does not read %q", option)
		}
	}
}
