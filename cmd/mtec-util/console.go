// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"sukramj.dev/go-modbus/protocol"

	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// console reads commands line by line and answers each on out.
type console struct {
	lines   *bufio.Scanner
	out     io.Writer
	catalog *registers.Map

	// Set together when the Modbus settings are usable, else all nil.
	settings *modbus.Config
	client   *modbus.Client
	reader   *modbus.Reader
}

// command is one word the console understands. arg is what follows the
// word on its line, trimmed; a command that needs it asks when it is empty.
type command struct {
	name, number, args, help string
	do                       func(c *console, ctx context.Context, arg string) error
}

// commands in the order of the help text. number is what selected the
// function up to 4.4.0; it is still understood, because scripts and issue
// reports pipe it in.
var commands = []command{
	{"list", "1", "", "the whole register catalog", (*console).list},
	{"groups", "2", "", "the register catalog, one table per group", (*console).listGroups},
	{"read", "3", "[GROUP|all]", "current values of a group", (*console).readGroups},
	{"get", "4", "[REGISTER]", "current value of one register", (*console).get},
	{"set", "5", "[REGISTER VALUE]", "write a register, after a confirmation", (*console).set},
}

var errNoSettings = errors.New("this command needs the inverter, and no Modbus settings were found: " +
	"pass --config, put a config.yaml in the search path, or set the MTEC_* environment variables " +
	"(MTEC_MODBUS_IP, MTEC_MODBUS_PORT, MTEC_MODBUS_TIMEOUT and MTEC_MQTT_SERVER)")

func newConsole(in io.Reader, out io.Writer, catalog *registers.Map) *console {
	return &console{lines: bufio.NewScanner(in), out: out, catalog: catalog}
}

// run answers commands until one ends the session or the input does.
func (c *console) run(ctx context.Context) {
	c.say("mtec-util: %d registers in %d groups\n", len(c.catalog.All), len(c.catalog.Groups))
	c.help()
	for {
		line, ok := c.ask("\nmtec> ")
		if !ok {
			c.say("\n")
			return
		}
		word, arg, _ := strings.Cut(line, " ")
		switch word = strings.ToLower(word); word {
		case "":
		case "help", "h", "?":
			c.help()
		case "quit", "q", "exit", "x":
			return
		default:
			i := slices.IndexFunc(commands, func(k command) bool { return word == k.name || word == k.number })
			if i < 0 {
				c.say("%q is not a command; help lists them\n", word)
				continue
			}
			if err := commands[i].do(c, ctx, strings.TrimSpace(arg)); err != nil {
				c.say("failed: %v\n", err)
			}
		}
	}
}

func (c *console) help() {
	c.table(func(row func(...any)) {
		for _, k := range commands {
			row("  "+k.name+" "+k.args, k.help)
		}
		row("  help", "this overview")
		row("  quit", "leave")
	})
}

// list prints the catalog, addresses ascending, calculated values last.
func (c *console) list(context.Context, string) error {
	c.table(func(row func(...any)) {
		row("ADDRESS", "GROUP", "KEY", "UNIT", "ACCESS", "NAME")
		for _, r := range byAddress(c.catalog.All) {
			row(address(r), r.Group, r.MQTT, r.Unit, access(r), r.Name)
		}
	})
	return nil
}

func (c *console) listGroups(context.Context, string) error {
	for _, g := range c.catalog.Groups {
		regs := byAddress(c.catalog.ByGroup(g))
		c.say("\n[%s] %d registers\n", g, len(regs))
		c.table(func(row func(...any)) {
			for _, r := range regs {
				row("  "+address(r), r.MQTT, r.Unit, access(r), r.Name)
			}
		})
	}
	return nil
}

// readGroups prints what the inverter answers for one group or for all. A
// group that fails does not stop the others.
func (c *console) readGroups(ctx context.Context, arg string) error {
	if c.client == nil {
		return errNoSettings
	}
	if arg == "" {
		names := make([]string, 0, len(c.catalog.Groups))
		for _, g := range c.catalog.Groups {
			names = append(names, string(g))
		}
		c.say("groups in the catalog: %s\n", strings.Join(names, " "))
		var ok bool
		if arg, ok = c.ask("which one? (empty = all) "); !ok {
			return nil
		}
	}
	groups := c.catalog.Groups
	if arg != "" && arg != "all" {
		g := registers.Group(arg)
		if !slices.Contains(groups, g) {
			return fmt.Errorf("the catalog has no group %q", arg)
		}
		groups = []registers.Group{g}
	}
	if err := c.connect(ctx); err != nil {
		return err
	}
	for _, g := range groups {
		values, err := c.reader.ReadGroup(ctx, g)
		c.say("\n[%s]\n", g)
		c.table(func(row func(...any)) {
			for _, r := range c.catalog.ByGroup(g) {
				// The reader names a value by its MQTT key, or by the
				// register's name when it has none.
				if v, ok := values[cmp.Or(r.MQTT, r.Name)]; ok {
					row("  "+address(r), r.Name, withUnit(v, r))
				}
			}
		})
		if err != nil {
			c.say("  incomplete:\n    %s\n", strings.ReplaceAll(err.Error(), "\n", "\n    "))
		}
	}
	return nil
}

func (c *console) get(ctx context.Context, arg string) error {
	if c.client == nil {
		return errNoSettings
	}
	if arg == "" {
		arg, _ = c.ask("address: ")
	}
	if arg == "" {
		return nil
	}
	r, err := c.onInverter(arg)
	if err != nil {
		return err
	}
	if err := c.connect(ctx); err != nil {
		return err
	}
	v, err := c.reader.ReadRegister(ctx, r.Key)
	if err != nil {
		return err
	}
	c.say("%s, %s: %s\n", r.Key, r.Name, withUnit(v, r))
	return nil
}

// set writes one register. Without an argument it first shows what can be
// written and the values in place. Nothing is sent before the user agreed
// to the change, old value beside new.
func (c *console) set(ctx context.Context, arg string) error {
	if c.client == nil {
		return errNoSettings
	}
	key, value, _ := strings.Cut(arg, " ")
	value = strings.TrimSpace(value)
	if key == "" {
		if err := c.connect(ctx); err != nil {
			return err
		}
		c.showWritable(ctx)
		if key, _ = c.ask("address: "); key == "" {
			return nil
		}
	}
	if value == "" {
		if value, _ = c.ask("new value: "); value == "" {
			return nil
		}
	}

	r, err := c.onInverter(key)
	if err != nil {
		return err
	}
	if !r.Writable {
		return fmt.Errorf("%s (%s) can only be read", r.Key, r.Name)
	}
	if err := c.connect(ctx); err != nil {
		return err
	}
	answer, _ := c.ask(fmt.Sprintf("%s, %s: change %s to %s on the inverter? [y/N] ",
		r.Key, r.Name, c.current(ctx, r), value))
	if a := strings.ToLower(answer); a != "y" && a != "yes" {
		c.say("nothing written\n")
		return nil
	}
	if err := c.write(ctx, r, value); err != nil {
		return err
	}
	c.say("written; the register now reads %s\n", c.current(ctx, r))
	return nil
}

func (c *console) showWritable(ctx context.Context) {
	c.table(func(row func(...any)) {
		row("ADDRESS", "VALUE", "NAME")
		for _, r := range byAddress(c.catalog.All) {
			if r.Writable && r.IsModbus() {
				row(r.Key, c.current(ctx, r), r.Name)
			}
		}
	})
}

// write takes the daemon's write path where the register has an MQTT key,
// so labels and scales are understood the same way.
func (c *console) write(ctx context.Context, r *registers.Register, value string) error {
	if r.MQTT != "" {
		return c.reader.WriteRegisterByMQTT(ctx, r.MQTT, value)
	}
	raw, err := directWriteValue(r, value)
	if err != nil {
		return err
	}
	return c.client.WriteSingleRegister(ctx, r.Address, raw)
}

// directWriteValue guards and coerces a value for the direct (no MQTT
// suffix) write branch so it matches the daemon write path:
// pseudo-registers are rejected (their Address is 0, so a raw write
// would hit a real Modbus register), and the catalog Scale is applied
// with the same uint16 range check as the daemon — the writable listing
// prints the scale-divided decoded value, so re-entering that value
// must round-trip to the raw value the device expects.
func directWriteValue(reg *registers.Register, value string) (uint16, error) {
	if !reg.IsModbus() {
		return 0, fmt.Errorf("register %s (%s) is a pseudo-register and cannot be written",
			reg.Key, reg.Name)
	}
	raw, err := modbus.ParseWriteValue(value, reg.Scale)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q for register %s: %w", value, reg.Key, err)
	}
	return raw, nil
}

// current is the register's value for display; a failed read is shown in
// its place.
func (c *console) current(ctx context.Context, r *registers.Register) string {
	v, err := c.reader.ReadRegister(ctx, r.Key)
	if err != nil {
		return "(unreadable)"
	}
	return withUnit(v, r)
}

// onInverter finds the register at a catalog address. A calculated value
// has none, so there is nothing to read or write.
func (c *console) onInverter(key string) (*registers.Register, error) {
	r, ok := c.catalog.ByKey[key]
	if !ok {
		return nil, fmt.Errorf("the catalog has no register %q", key)
	}
	if !r.IsModbus() {
		return nil, fmt.Errorf("%s (%s) is calculated by the daemon, not a register of the inverter", r.Key, r.Name)
	}
	return r, nil
}

// connect dials on the first command that needs the inverter; later calls
// use the open connection. It says so first, because MODBUS_TIMEOUT may be
// up to 600 s and a silent wait looks like a hang.
func (c *console) connect(ctx context.Context) error {
	if c.client.IsConnected() {
		return nil
	}
	c.say("connecting to %s:%d (timeout %ds)...\n",
		c.settings.Host, c.settings.Port, int(c.settings.Timeout.Seconds()))
	if err := c.client.Connect(ctx); err != nil {
		if _, ok := errors.AsType[*protocol.ExceptionError](err); ok {
			c.say("  the inverter answered with a Modbus exception: the connection works, the request was refused\n")
		}
		return fmt.Errorf("modbus connect %s:%d: %w", c.settings.Host, c.settings.Port, err)
	}
	return nil
}

// ask prints question and returns the next input line, trimmed; ok is false
// at the end of the input.
func (c *console) ask(question string) (line string, ok bool) {
	c.say("%s", question)
	if !c.lines.Scan() {
		return "", false
	}
	return strings.TrimSpace(c.lines.Text()), true
}

func (c *console) say(format string, args ...any) {
	_, _ = fmt.Fprintf(c.out, format, args...)
}

// table aligns the rows fill hands to row.
func (c *console) table(fill func(row func(...any))) {
	w := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	fill(func(cells ...any) {
		for i, cell := range cells {
			if i > 0 {
				_, _ = fmt.Fprint(w, "\t")
			}
			_, _ = fmt.Fprint(w, cell)
		}
		_, _ = fmt.Fprintln(w)
	})
	_ = w.Flush()
}

// address is the register's address, or a dash for a calculated value.
func address(r *registers.Register) string {
	if !r.IsModbus() {
		return "-"
	}
	return r.Key
}

func access(r *registers.Register) string {
	if r.Writable {
		return "read/write"
	}
	return "read"
}

func withUnit(v any, r *registers.Register) string {
	return strings.TrimSpace(fmt.Sprintf("%v %s", v, r.Unit))
}

// byAddress returns a sorted copy: registers by address, then the
// calculated values by name.
func byAddress(regs []*registers.Register) []*registers.Register {
	return slices.SortedFunc(slices.Values(regs), func(a, b *registers.Register) int {
		if a.IsModbus() != b.IsModbus() {
			if a.IsModbus() {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Address, b.Address), cmp.Compare(a.Key, b.Key))
	})
}
