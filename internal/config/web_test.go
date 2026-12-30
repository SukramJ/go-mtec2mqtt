// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// webYAML is minimumYAML plus a WEB_ENABLE block, parameterised by the
// caller-supplied extra lines.
func webYAML(extra string) string {
	return minimumYAML + "WEB_ENABLE: true\n" + extra
}

func TestWebDefaultsBindLocalhost(t *testing.T) {
	c, err := Load(strings.NewReader(minimumYAML), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.WebBind != DefaultWebBind {
		t.Errorf("WEB_BIND default = %q, want %q", c.WebBind, DefaultWebBind)
	}
	if c.WebEnable {
		t.Error("WEB_ENABLE should default to false")
	}
}

func TestWebEnabledValidBind(t *testing.T) {
	c, err := Load(strings.NewReader(webYAML("WEB_BIND: 0.0.0.0:9099\n")), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !c.WebEnable || c.WebBind != "0.0.0.0:9099" {
		t.Errorf("unexpected web config: enable=%v bind=%q", c.WebEnable, c.WebBind)
	}
}

func TestWebBadBindRejected(t *testing.T) {
	_, err := Load(strings.NewReader(webYAML("WEB_BIND: not-a-hostport\n")), nil)
	if err == nil || !strings.Contains(err.Error(), "WEB_BIND") {
		t.Fatalf("expected WEB_BIND error, got %v", err)
	}
}

func TestWebBadPortRejected(t *testing.T) {
	_, err := Load(strings.NewReader(webYAML("WEB_BIND: 127.0.0.1:99999\n")), nil)
	if err == nil || !strings.Contains(err.Error(), "WEB_BIND port") {
		t.Fatalf("expected WEB_BIND port error, got %v", err)
	}
}

func TestWebAuthMustBePaired(t *testing.T) {
	_, err := Load(strings.NewReader(webYAML("WEB_USER: admin\n")), nil)
	if err == nil || !strings.Contains(err.Error(), "WEB_USER and WEB_PASSWORD") {
		t.Fatalf("expected paired-auth error, got %v", err)
	}
}

func TestWebAuthPairedOK(t *testing.T) {
	c, err := Load(strings.NewReader(webYAML("WEB_USER: admin\nWEB_PASSWORD: secret\n")), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.WebUser != "admin" || c.WebPassword != "secret" {
		t.Errorf("auth not parsed: user=%q", c.WebUser)
	}
}

func TestWebDisabledSkipsValidation(t *testing.T) {
	// A bogus bind must not block startup when the UI is off.
	c, err := Load(strings.NewReader(minimumYAML+"WEB_ENABLE: false\nWEB_BIND: garbage\n"), nil)
	if err != nil {
		t.Fatalf("disabled web should skip bind validation, got %v", err)
	}
	if c.WebEnable {
		t.Error("WEB_ENABLE should be false")
	}
}

func TestWebAccessLists(t *testing.T) {
	t.Parallel()
	c, err := Load(strings.NewReader(minimumYAML), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.WebAllowedHosts)+len(c.WebTrustedProxyPrefixes())+len(c.WebAllowedPeerPrefixes()) != 0 {
		t.Errorf("a web access list is set by default: %+v", c)
	}

	// From the file as lists, from the environment separated by commas; a
	// bare address is a prefix with that one address.
	for name, load := range map[string]func() (*Config, error){
		"file": func() (*Config, error) {
			return Load(strings.NewReader(minimumYAML+`WEB_ENABLE: true
WEB_ALLOWED_HOSTS: [nas.local, " bridge "]
WEB_TRUSTED_PROXIES: ["172.30.32.2/32"]
WEB_ALLOWED_PEERS: ["192.168.1.0/24", "fd00::1"]
`), nil)
		},
		"environment": func() (*Config, error) {
			return Load(strings.NewReader(minimumYAML), fakeEnv{vars: map[string]string{
				"MTEC_WEB_ENABLE":          "true",
				"MTEC_WEB_ALLOWED_HOSTS":   " nas.local, bridge ,,",
				"MTEC_WEB_TRUSTED_PROXIES": "172.30.32.2",
				"MTEC_WEB_ALLOWED_PEERS":   "192.168.1.0/24,fd00::1",
			}})
		},
	} {
		c, err := load()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(c.WebAllowedHosts, []string{"nas.local", "bridge"}) {
			t.Errorf("%s: WEB_ALLOWED_HOSTS = %q", name, c.WebAllowedHosts)
		}
		if got := c.WebTrustedProxyPrefixes(); len(got) != 1 || got[0].String() != "172.30.32.2/32" {
			t.Errorf("%s: WEB_TRUSTED_PROXIES = %v", name, got)
		}
		if got := c.WebAllowedPeerPrefixes(); len(got) != 2 || got[0].String() != "192.168.1.0/24" || got[1].String() != "fd00::1/128" {
			t.Errorf("%s: WEB_ALLOWED_PEERS = %v", name, got)
		}
	}
}

func TestWebAccessListValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ key, value string }{
		{"WEB_ALLOWED_HOSTS", "http://nas.local"},
		{"WEB_ALLOWED_HOSTS", "nas.local:8080"},
		{"WEB_ALLOWED_HOSTS", "*.local"},
		{"WEB_TRUSTED_PROXIES", "proxy.local"},
		{"WEB_TRUSTED_PROXIES", "172.30.32.2/33"},
		{"WEB_ALLOWED_PEERS", "192.168.1"},
	} {
		env := fakeEnv{vars: map[string]string{"MTEC_WEB_ENABLE": "true", "MTEC_" + tc.key: tc.value}}
		_, err := Load(strings.NewReader(minimumYAML), env)
		refused, ok := errors.AsType[*ValidationError](err)
		if !ok || !strings.Contains(err.Error(), tc.key) || !strings.Contains(err.Error(), tc.value) {
			t.Errorf("%s=%s: %v, want a validation error naming both", tc.key, tc.value, err)
			continue
		}
		if refused.Config == nil || refused.Config.MQTTServer != "localhost" {
			t.Errorf("%s=%s: the error does not carry the refused configuration", tc.key, tc.value)
		}
	}
	for _, host := range []string{"nas", "nas_1.fritz.box", "192.168.1.5", "::1"} {
		env := fakeEnv{vars: map[string]string{"MTEC_WEB_ENABLE": "true", "MTEC_WEB_ALLOWED_HOSTS": host}}
		if _, err := Load(strings.NewReader(minimumYAML), env); err != nil {
			t.Errorf("WEB_ALLOWED_HOSTS=%s: %v", host, err)
		}
	}
}
