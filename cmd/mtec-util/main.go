// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

// Command mtec-util is a small console for the registers of an M-TEC
// Energybutler: it shows the register catalog, reads registers from the
// inverter and writes the writable ones. It needs no broker and no running
// daemon, so it also answers whether the inverter is reachable at all.
//
// The commands are in console.go; this file finds the catalog and the
// Modbus settings.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/SukramJ/go-mtec2mqtt/internal/config"
	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
	"github.com/SukramJ/go-mtec2mqtt/internal/version"
)

const registersFilename = "registers.yaml"

func main() {
	configPath := flag.String("config", "",
		"explicit config.yaml path (defaults to the standard search order)")
	registersPath := flag.String("registers", "",
		"explicit registers.yaml path (defaults next to the binary)")
	showVersion := flag.Bool("version", false, "print build info and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.String())
		return
	}

	// Warnings and errors only: the console's own output is what the user reads.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr,
		&slog.HandlerOptions{Level: slog.LevelWarn})))

	if err := run(*configPath, *registersPath, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mtec-util:", err)
		os.Exit(1)
	}
}

// run starts the console on in and out; main passes stdin and stdout.
func run(configPath, registersPath string, in io.Reader, out io.Writer) error {
	catalog, err := loadCatalog(registersPath)
	if err != nil {
		return err
	}

	// Without usable settings the console still shows the catalog. The
	// client is only built here; it dials when a command first needs the
	// inverter ([console.connect]).
	c := newConsole(in, out, catalog)
	if cfg := resolveModbusConfig(configPath, out); cfg != nil {
		c.settings = cfg
		c.client = modbus.New(*cfg)
		c.reader = modbus.NewReader(c.client, catalog)
		defer func() { _ = c.client.Close() }()
	}
	c.run(context.Background())
	return nil
}

// --- setup ------------------------------------------------------------------

func loadCatalog(explicit string) (*registers.Map, error) {
	path := explicit
	if path == "" {
		path = locateRegisters()
	}
	if path == "" {
		return nil, fmt.Errorf("no %s found (place it next to the binary or pass --registers)",
			registersFilename)
	}
	m, _, err := registers.Load(path)
	return m, err
}

func locateRegisters() string {
	candidates := []string{}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), registersFilename))
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, registersFilename))
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// resolveModbusConfig locates and loads the daemon config and turns it
// into a [modbus.Config] — no TCP I/O happens here, only file/env
// lookup, so it is safe to call before the console starts. On any
// failure it prints a one-line note and returns nil; the console then
// has no client and only its catalog commands work.
//
// Search order mirrors the daemon's loadConfig (cmd/mtec2mqtt/main.go):
// an explicit path (flag) or a located config.yaml is loaded as a file;
// only when neither exists does it fall back to a pure MTEC_*
// environment config, same as the HA add-on / an env-only `docker run`
// that ships no config.yaml at all — mtec-util rides along as that same
// image's diagnostic tool and must keep working in that mode too.
func resolveModbusConfig(explicit string, out io.Writer) *modbus.Config {
	env := config.OSEnv{}
	path := explicit
	if path == "" {
		if located, ok := config.Locate(env); ok {
			path = located
		}
	}

	var cfg *config.Config
	var err error
	if path != "" {
		cfg, err = config.LoadFile(path, env)
		if err != nil {
			_, _ = fmt.Fprintf(out, "note: config %s: %v — read, get and set are not available\n", path, err)
			return nil
		}
	} else {
		cfg, err = config.Load(strings.NewReader(""), env)
		if err != nil {
			_, _ = fmt.Fprintf(out,
				"note: no config.yaml found and MTEC_* environment alone is not a usable config: %v — read, get and set are not available\n",
				err)
			return nil
		}
		_, _ = fmt.Fprintln(out, "note: no config.yaml found — using MTEC_* environment variables only")
	}

	return &modbus.Config{
		Host:    cfg.ModbusIP,
		Port:    cfg.ModbusPort,
		UnitID:  cfg.ModbusSlave,
		Timeout: cfg.ModbusTimeoutDuration(),
	}
}
