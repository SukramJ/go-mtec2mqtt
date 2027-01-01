// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
)

// These tests cover the way back from a forced battery mode: through a lost
// answer, a failed write, a restart and a mode the operator chose.

const evccModeTopic = "MTEC/set/MTEC-TEST-001/evcc/battery/batterymode"

var errLostAnswer = errors.New("answer lost")

// fastEVCC shortens the write retry and the evcc loop.
func fastEVCC(t *testing.T) {
	t.Helper()
	shortenWriteRetry(t)
	oldMin, oldMax := evccWatchdogMinTick, evccWatchdogMaxTick
	evccWatchdogMinTick, evccWatchdogMaxTick = 5*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { evccWatchdogMinTick, evccWatchdogMaxTick = oldMin, oldMax })
}

// shortenLinkWait shortens the watchdog's period and the wait of a write for
// the connection.
func shortenLinkWait(t *testing.T) {
	t.Helper()
	oldTick, oldWait := watchdogTick, writeLinkWait
	watchdogTick, writeLinkWait = 10*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { watchdogTick, writeLinkWait = oldTick, oldWait })
}

func (s *stubReader) loseAnswers(n int) {
	s.mu.Lock()
	s.lostAnswers, s.lostErr = n, errLostAnswer
	s.mu.Unlock()
}

// modeRegister is what the simulated inverter holds in the mode register.
func (s *stubReader) modeRegister() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.regs["52000"]
}

func (s *stubReader) setModeRegister(code int) {
	s.mu.Lock()
	s.regs["52000"] = code
	s.mu.Unlock()
}

// batteryModes lists the battery modes published so far, in order.
func batteryModes(stub *stubMQTT) []string {
	var out []string
	for _, p := range stub.snapshotPublishes() {
		if p.topic != evccBase+"battery/batterymode" {
			continue
		}
		var item struct {
			Val string `json:"val"`
		}
		if json.Unmarshal(p.payload, &item) == nil {
			out = append(out, item.Val)
		}
	}
	return out
}

func lastBatteryMode(stub *stubMQTT) string {
	if m := batteryModes(stub); len(m) > 0 {
		return m[len(m)-1]
	}
	return ""
}

func waitMode(t *testing.T, reader *stubReader, stub *stubMQTT, register int, published string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reader.modeRegister() == register && lastBatteryMode(stub) == published {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("register %v, published %v, writes %v; want register %d and %q",
		reader.modeRegister(), batteryModes(stub), reader.snapshotWrites(), register, published)
}

// A write whose answer is lost may have been applied. The mode to restore
// stays the one the inverter had before the command.
func TestEVCCNormalRestoresAfterALostAnswer(t *testing.T) {
	fastEVCC(t)
	c, reader, stub, _ := buildEVCC(t, 257)
	stop := startRun(t, c, stub)
	defer stop()
	reader.loseAnswers(1)
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")
	stub.deliver(evccModeTopic, []byte("normal"))
	waitMode(t, reader, stub, 257, "normal")
}

// The same when the command was given up: the inverter charges, no attempt
// was confirmed, and the published mode says that it is not known.
func TestEVCCNormalRestoresAfterAnUnconfirmedCharge(t *testing.T) {
	fastEVCC(t)
	c, reader, stub, _ := buildEVCC(t, 257)
	stop := startRun(t, c, stub)
	defer stop()
	reader.mu.Lock()
	apply := reader.afterWrite
	reader.afterWrite = func(key, value string) {
		apply(key, value)
		reader.readErr = modbus.ErrNotConnected // the link went with the answer
	}
	reader.mu.Unlock()
	reader.loseAnswers(1)
	stub.deliver(evccModeTopic, []byte("charge"))
	waitFor(t, "charge in the register", func() bool { return reader.modeRegister() == 259 })
	time.Sleep(50 * time.Millisecond) // the remaining attempts
	if got := lastBatteryMode(stub); got != "unknown" {
		t.Errorf("published %q for an unconfirmed charge, want unknown", got)
	}
	reader.mu.Lock()
	reader.readErr, reader.afterWrite = nil, apply
	reader.mu.Unlock()
	stub.deliver(evccModeTopic, []byte("normal"))
	waitMode(t, reader, stub, 257, "normal")
}

// A normal that arrives while the charge command is still being carried out
// has the last word.
func TestEVCCNormalWhileChargeIsPending(t *testing.T) {
	c, reader, stub, _ := buildEVCC(t, 257)
	fastEVCC(t)
	stop := startRun(t, c, stub)
	defer stop()
	reading, release := make(chan struct{}, 8), make(chan struct{})
	reader.mu.Lock()
	reader.beforeRead = func(string) { reading <- struct{}{}; <-release }
	reader.mu.Unlock()

	stub.deliver(evccModeTopic, []byte("charge"))
	select {
	case <-reading:
	case <-time.After(2 * time.Second):
		t.Fatal("the charge command never read the mode")
	}
	stub.deliver(evccModeTopic, []byte("normal"))
	time.Sleep(50 * time.Millisecond) // through the command router
	close(release)
	time.Sleep(100 * time.Millisecond)
	waitMode(t, reader, stub, 257, "normal")
}

// A normal that failed is carried out later without a new command, with the
// timeout off.
func TestEVCCFailedNormalIsRetried(t *testing.T) {
	c, reader, stub, clock := buildEVCC(t, 257)
	fastEVCC(t)
	stop := startRun(t, c, stub)
	defer stop()
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")

	before := reader.attempts()
	reader.failWrites(writeRetries, modbus.ErrNotConnected)
	stub.deliver(evccModeTopic, []byte("normal"))
	waitFor(t, "the failed attempts", func() bool { return reader.attempts() == before+writeRetries })
	time.Sleep(50 * time.Millisecond)
	if got := reader.modeRegister(); got != 259 {
		t.Fatalf("register %v after failed writes, want 259", got)
	}
	clock.advance(time.Minute)
	waitMode(t, reader, stub, 257, "normal")
}

// While the link is down nothing is tried; after the reconnect the normal is
// carried out at once, whatever the wait had grown to.
func TestEVCCFailedNormalIsRetriedAfterReconnect(t *testing.T) {
	c, reader, stub, _ := buildEVCC(t, 257)
	link := c.deps.Modbus.(*stubModbus)
	fastEVCC(t)
	shortenLinkWait(t)
	stop := startRun(t, c, stub)
	defer stop()
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")

	link.failConnects(errInjected{})
	link.connected.Store(false)
	before, connects := reader.attempts(), link.connectCalls.Load()
	stub.deliver(evccModeTopic, []byte("normal"))
	waitFor(t, "the given up command", func() bool { return link.connectCalls.Load() > connects+1 })
	time.Sleep(50 * time.Millisecond)
	if n := reader.attempts(); n != before {
		t.Fatalf("%d writes while the link is down, want none", n-before)
	}
	link.failConnects(nil) // the clock stands still: only the reconnect counts
	waitMode(t, reader, stub, 257, "normal")
}

// restartEVCC is a second bridge process over the same data directory.
func restartEVCC(t *testing.T, dir string, register int) (*Coordinator, *stubReader, *stubMQTT, *evccClock) {
	t.Helper()
	c, reader, stub, clock := buildEVCC(t, register)
	c.deps.DataDir = dir
	return c, reader, stub, clock
}

// chargeThenStop leaves the inverter charging and the bridge stopped.
func chargeThenStop(t *testing.T, dir string) {
	t.Helper()
	c, reader, stub, _ := restartEVCC(t, dir, 257)
	stop := startRun(t, c, stub)
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")
	stop()
}

func TestEVCCRestartKeepsTheModeToRestore(t *testing.T) {
	fastEVCC(t)
	dir := t.TempDir()
	chargeThenStop(t, dir)

	c, reader, stub, _ := restartEVCC(t, dir, 259)
	stop := startRun(t, c, stub)
	defer stop()
	waitMode(t, reader, stub, 259, "charge")
	if m := batteryModes(stub); slices.Contains(m, "normal") {
		t.Fatalf("published %v while the inverter charges", m)
	}
	stub.deliver(evccModeTopic, []byte("charge")) // evcc's repeat
	time.Sleep(50 * time.Millisecond)
	stub.deliver(evccModeTopic, []byte("normal"))
	waitMode(t, reader, stub, 257, "normal")
}

// The timeout goes on across a restart, without any command.
func TestEVCCTimeoutAfterRestart(t *testing.T) {
	fastEVCC(t)
	dir := t.TempDir()
	chargeThenStop(t, dir)

	c, reader, stub, clock := restartEVCC(t, dir, 259)
	c.deps.Cfg.EVCCBatteryModeTimeout = 60
	stop := startRun(t, c, stub)
	defer stop()
	clock.advance(50 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if got := reader.snapshotWrites(); len(got) != 0 {
		t.Fatalf("writes %v before the timeout", got)
	}
	clock.advance(20 * time.Second)
	waitMode(t, reader, stub, 257, "normal")
}

// A normal that was still pending when the bridge stopped is carried out
// after the start.
func TestEVCCPendingNormalSurvivesRestart(t *testing.T) {
	fastEVCC(t)
	dir := t.TempDir()
	c, reader, stub, _ := restartEVCC(t, dir, 257)
	stop := startRun(t, c, stub)
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")
	before := reader.attempts()
	reader.failWrites(1000, modbus.ErrNotConnected)
	stub.deliver(evccModeTopic, []byte("normal"))
	waitFor(t, "a failed attempt", func() bool { return reader.attempts() > before })
	stop()

	c, reader, stub, _ = restartEVCC(t, dir, 259)
	stop = startRun(t, c, stub)
	defer stop()
	waitMode(t, reader, stub, 257, "normal")
}

// The way back is on disk before the inverter is written, readable by the
// bridge's user only.
func TestEVCCStoresBeforeWriting(t *testing.T) {
	fastEVCC(t)
	dir := t.TempDir()
	c, reader, stub, _ := restartEVCC(t, dir, 257)
	var atWrite []string
	apply := reader.afterWrite
	reader.afterWrite = func(key, value string) {
		files, _ := filepath.Glob(filepath.Join(dir, "evcc-batterymode-*.json"))
		for _, f := range files {
			b, _ := os.ReadFile(f)
			atWrite = append(atWrite, string(b))
		}
		apply(key, value)
	}
	stop := startRun(t, c, stub)
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")
	stop()

	if len(atWrite) != 1 || !strings.Contains(atWrite[0], `"restore": 257`) || !strings.Contains(atWrite[0], `"wanted": "charge"`) {
		t.Fatalf("on disk at the write: %q, want the mode to restore and the wanted mode", atWrite)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("data directory holds %v (%v), want this file and the inverter's", entries, err)
	}
	info, err := entries[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, want 0600", info.Mode().Perm())
	}
}

// Without a stored state the bridge cannot know whose Economic or UPS mode
// it finds: it says so, restores nothing and claims no normal.
func TestEVCCUnknownAtStartWithoutStoredState(t *testing.T) {
	fastEVCC(t)
	c, reader, stub, clock := buildEVCC(t, 259)
	stop := startRun(t, c, stub)
	defer stop()
	waitMode(t, reader, stub, 259, "unknown")
	stub.deliver(evccModeTopic, []byte("normal"))
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")
	stub.deliver(evccModeTopic, []byte("normal"))
	waitMode(t, reader, stub, 259, "unknown")
	if m := batteryModes(stub); slices.Contains(m, "normal") {
		t.Fatalf("published %v while the inverter is in UPS mode", m)
	}
	if got := reader.snapshotWrites(); len(got) != 0 {
		t.Fatalf("writes %v, want none", got)
	}
	// The operator ends it.
	reader.setModeRegister(257)
	clock.advance(2 * time.Minute)
	waitMode(t, reader, stub, 257, "normal")
}

// A stored state that is damaged or another inverter's is not used.
func TestEVCCIgnoresAForeignOrDamagedState(t *testing.T) {
	fastEVCC(t)
	for name, change := range map[string]func(string) string{
		"damaged":     func(string) string { return "{" },
		"other":       func(s string) string { return strings.ReplaceAll(s, "MTEC-TEST-001", "OTHER") },
		"version":     func(s string) string { return strings.Replace(s, `"version": 1`, `"version": 9`, 1) },
		"no register": func(s string) string { return strings.Replace(s, `"restore": 257`, `"restore": 70000`, 1) },
	} {
		dir := t.TempDir()
		chargeThenStop(t, dir)
		files, _ := filepath.Glob(filepath.Join(dir, "evcc-batterymode-*.json"))
		if len(files) != 1 {
			t.Fatalf("files %v", files)
		}
		b, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(files[0], []byte(change(string(b))), 0o600); err != nil {
			t.Fatal(err)
		}
		c, reader, stub, _ := restartEVCC(t, dir, 259)
		stop := startRun(t, c, stub)
		waitMode(t, reader, stub, 259, "unknown")
		stub.deliver(evccModeTopic, []byte("normal"))
		time.Sleep(50 * time.Millisecond)
		stop()
		if got := reader.snapshotWrites(); len(got) != 0 {
			t.Errorf("%s: writes %v, want none", name, got)
		}
	}
}

// With the profile switched off nobody ends a mode it left behind, so the
// start does.
func TestEVCCSwitchedOffEndsAHeldMode(t *testing.T) {
	fastEVCC(t)
	dir := t.TempDir()
	chargeThenStop(t, dir)
	c, reader, stub, _ := restartEVCC(t, dir, 259)
	c.deps.Cfg.EVCCEnable = false
	stop := startRun(t, c, stub)
	defer stop()
	waitFor(t, "257 in the register", func() bool { return reader.modeRegister() == 257 })
	if m := batteryModes(stub); len(m) != 0 {
		t.Fatalf("published %v with EVCC_ENABLE off", m)
	}
}

// A mode the operator chose during a hold stays: normal restores only while
// the inverter still has a mode the bridge sent. A later command starts from
// the operator's mode.
func TestEVCCNormalKeepsTheOperatorsMode(t *testing.T) {
	fastEVCC(t)
	c, reader, stub, _ := buildEVCC(t, 257)
	stop := startRun(t, c, stub)
	defer stop()
	stub.deliver(evccModeTopic, []byte("holddischarge"))
	waitMode(t, reader, stub, 258, "holddischarge")
	reader.setModeRegister(512)
	stub.deliver(evccModeTopic, []byte("normal"))
	waitMode(t, reader, stub, 512, "normal")

	stub.deliver(evccModeTopic, []byte("holddischarge"))
	waitMode(t, reader, stub, 258, "holddischarge")
	reader.setModeRegister(257)
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")
	stub.deliver(evccModeTopic, []byte("normal"))
	waitMode(t, reader, stub, 257, "normal")
	want := []writeCall{{"mode", "258"}, {"mode", "258"}, {"mode", "259"}, {"mode", "257"}}
	if got := reader.snapshotWrites(); !slices.Equal(got, want) {
		t.Fatalf("writes %v, want %v", got, want)
	}
}

// A data directory that cannot be written costs the restart, not the command.
func TestEVCCWorksWithoutAWritableDataDir(t *testing.T) {
	fastEVCC(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, reader, stub, _ := restartEVCC(t, filepath.Join(file, "sub"), 257)
	stop := startRun(t, c, stub)
	defer stop()
	stub.deliver(evccModeTopic, []byte("charge"))
	waitMode(t, reader, stub, 259, "charge")
	stub.deliver(evccModeTopic, []byte("normal"))
	waitMode(t, reader, stub, 257, "normal")
}

// The web path of the command, before the write worker runs.
func TestEVCCWriteWithoutWorker(t *testing.T) {
	c, reader, _, _ := buildEVCC(t, 257)
	c.deps.Modbus.(*stubModbus).confirm(c)
	ctx := context.Background()
	if err := c.tryInitFromStatic(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value string
		want  int
	}{{"charge", 259}, {"normal", 257}} {
		if err := c.Write(ctx, batteryModeWriteKey, tc.value); err != nil {
			t.Fatal(err)
		}
		if got := reader.modeRegister(); got != tc.want {
			t.Fatalf("%s: register %v, want %d", tc.value, got, tc.want)
		}
	}
	if err := c.Write(ctx, batteryModeWriteKey, "discharge"); !errors.Is(err, modbus.ErrValueParse) {
		t.Fatalf("unknown mode: %v", err)
	}
}

// A normal whose answer is lost may have been applied. Until that is settled
// the published mode is unknown, and the mode sent again is carried out, not
// taken for the one still in force.
func TestEVCCModeAgainAfterAnUnconfirmedNormal(t *testing.T) {
	for mode, code := range map[string]int{"holddischarge": 258, "charge": 259} {
		t.Run(mode, func(t *testing.T) {
			fastEVCC(t)
			c, reader, stub, _ := buildEVCC(t, 257)
			stop := startRun(t, c, stub)
			defer stop()
			stub.deliver(evccModeTopic, []byte(mode))
			waitMode(t, reader, stub, code, mode)

			reader.mu.Lock()
			apply := reader.afterWrite
			reader.afterWrite = func(key, value string) {
				apply(key, value)
				reader.readErr = modbus.ErrNotConnected // the link went with the answer
			}
			reader.mu.Unlock()
			reader.loseAnswers(1)
			stub.deliver(evccModeTopic, []byte("normal"))
			waitMode(t, reader, stub, 257, "unknown")
			time.Sleep(50 * time.Millisecond) // the remaining attempts
			reader.mu.Lock()
			reader.readErr, reader.afterWrite = nil, apply
			reader.mu.Unlock()

			// The clock stands still, so the bridge's own retry is not due.
			stub.deliver(evccModeTopic, []byte(mode))
			waitMode(t, reader, stub, code, mode)
			stub.deliver(evccModeTopic, []byte("normal"))
			waitMode(t, reader, stub, 257, "normal")
		})
	}
}

// With EVCC_ENABLE off nothing would end the mode or show it.
func TestEVCCWriteRefusedWhenSwitchedOff(t *testing.T) {
	c, reader, stub, _ := buildEVCC(t, 257)
	c.deps.Cfg.EVCCEnable = false
	stop := startRun(t, c, stub)
	defer stop()
	if err := c.Write(context.Background(), batteryModeWriteKey, "charge"); !errors.Is(err, modbus.ErrNotWritable) {
		t.Errorf("err = %v, want ErrNotWritable", err)
	}
	if got := reader.snapshotWrites(); len(got) != 0 {
		t.Errorf("writes %v, want none", got)
	}
}

// Before the serial is known the state of an earlier run is not loaded, and
// loading it would replace what a command had stored.
func TestEVCCWriteRefusedBeforeTheStateIsLoaded(t *testing.T) {
	c, reader, _, _ := buildEVCC(t, 257)
	if err := c.Write(context.Background(), batteryModeWriteKey, "charge"); !errors.Is(err, modbus.ErrNotConnected) {
		t.Errorf("err = %v, want ErrNotConnected", err)
	}
	if got := reader.snapshotWrites(); len(got) != 0 {
		t.Errorf("writes %v, want none", got)
	}
	if rec := c.evcc.record(); rec.Wanted != "" || rec.held() {
		t.Errorf("record %+v, want none", rec)
	}
}
