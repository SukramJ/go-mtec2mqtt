// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
	"github.com/SukramJ/go-mtec2mqtt/internal/modbus"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// These tests cover what the bridge does when something is missing: the
// broker, the inverter, or the run before.

const (
	deviceDoc  = "homeassistant/device/mtec-test-001/config"
	setMode    = "MTEC/set/MTEC-TEST-001/config/mode"
	baseStatus = "MTEC/status/MTEC-TEST-001/now_base/grid_power"
)

var errException = errors.New("modbus: exception 4")

// background runs c until stop, which waits for the end. ended carries what Run
// returned.
func background(t *testing.T, c *Coordinator) (ended <-chan error, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done, over := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(over)
		done <- c.Run(ctx)
	}()
	return done, func() {
		cancel()
		<-over
	}
}

// last returns the payload last published on topic.
func last(stub *stubMQTT, topic string) string {
	out := ""
	for _, p := range stub.snapshotPublishes() {
		if p.topic == topic {
			out = string(p.payload)
		}
	}
	return out
}

func count(stub *stubMQTT, topic string) int {
	n := 0
	for _, p := range stub.snapshotPublishes() {
		if p.topic == topic {
			n++
		}
	}
	return n
}

// val is the value of the status object last published on topic.
func val(stub *stubMQTT, topic string) any {
	var item struct {
		Val any `json:"val"`
	}
	_ = json.Unmarshal([]byte(last(stub, topic)), &item)
	return item.Val
}

func (s *stubReader) set(g registers.Group, key string, v any) {
	s.mu.Lock()
	s.groupData[g][key] = v
	s.mu.Unlock()
}

func (s *stubReader) fail(err error, groups ...registers.Group) {
	s.mu.Lock()
	for _, g := range groups {
		s.failReads[g] = err
	}
	s.mu.Unlock()
}

func (s *stubReader) reads(g registers.Group) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[g]
}

// The battery is released without a broker: nobody else can do it.
func TestEVCCTimeoutWithoutABroker(t *testing.T) {
	fastEVCC(t)
	shortenStartupBackoff(t)
	dir := t.TempDir()
	chargeThenStop(t, dir)
	c, reader, stub, clock := restartEVCC(t, dir, 259)
	c.deps.Cfg.EVCCBatteryModeTimeout = 60
	stub.subscribeFailures = 1 << 30
	_, stop := background(t, c)
	defer stop()
	clock.advance(70 * time.Second)
	waitFor(t, "the inverter's own mode", func() bool { return reader.modeRegister() == 257 })
}

// A broker that refuses one subscription costs what it is for, no more.
func TestARefusedSubscriptionHoldsNothingUp(t *testing.T) {
	for _, filter := range []string{"homeassistant/status", "MTEC/set/+/+/+"} {
		c, _, stub, _ := buildDeps(t, true)
		stub.refuse = filter
		_, stop := background(t, c)
		waitFor(t, "a value with "+filter+" refused", func() bool { return last(stub, baseStatus) != "" })
		stop()
	}
}

func TestNoBirthSubscriptionWithoutHomeAssistant(t *testing.T) {
	c, _, stub, _ := buildDeps(t, false)
	_, stop := background(t, c)
	defer stop()
	waitFor(t, "a value", func() bool { return last(stub, baseStatus) != "" })
	if n := stub.countSubscribes("homeassistant/status"); n != 0 {
		t.Errorf("subscribed Home Assistant's birth topic %d times with HASS_ENABLE off", n)
	}
}

// Somebody cleared the document on the broker, or Home Assistant lost it:
// its birth message gets it again, though the connection is the same.
func TestABirthSendsTheDocumentAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _, stub, _ := buildDeps(t, true)
		c.deps.Cfg.HASSBirthGracetime = 0
		ended, stop := background(t, c)
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if n := count(stub, deviceDoc); n != 1 {
			t.Errorf("%d documents before the birth, want 1", n)
		}
		stub.deliver("homeassistant/status", []byte("online"))
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if n := count(stub, deviceDoc); n != 2 {
			t.Errorf("%d documents after the birth, want 2", n)
		}
		stop()
		<-ended
	})
}

// The bridge shows itself as ready only when it carries commands out.
func TestReadyMeansCommandsAreCarriedOut(t *testing.T) {
	c, reader, stub, _ := buildDeps(t, true)
	c.deps.Cfg.HASSBirthGracetime = 2
	_, stop := background(t, c)
	defer stop()
	waitFor(t, "connected 2 and the command route", func() bool {
		stub.mu.Lock()
		_, up := stub.handlers["MTEC/set/+/+/+"]
		stub.mu.Unlock()
		return up && last(stub, "MTEC/connected") == "2"
	})
	stub.deliver(setMode, []byte("Eco"))
	waitFor(t, "the write", func() bool { return len(reader.snapshotWrites()) == 1 })
}

// The gateway accepts the connection, the inverter behind it is not up yet.
func TestASilentInverterAtTheStartIsNotReachable(t *testing.T) {
	old := staticRetry
	staticRetry = 5 * time.Millisecond
	t.Cleanup(func() { staticRetry = old })
	c, reader, stub, _ := buildDeps(t, false)
	reader.fail(errException, registers.GroupStatic)
	_, stop := background(t, c)
	defer stop()
	waitFor(t, "three reads", func() bool { return reader.reads(registers.GroupStatic) >= 3 })
	if got := last(stub, "MTEC/connected"); got == "2" {
		t.Error("connected is 2 while nothing answers")
	}
	reader.fail(nil, registers.GroupStatic)
	waitFor(t, "connected 2", func() bool { return last(stub, "MTEC/connected") == "2" })
}

// An open socket is no inverter: while it answers nothing it is away, and one
// group that fails says nothing.
func TestReachableMeansAnswering(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, reader, stub, _ := buildDeps(t, false)
		ended, stop := background(t, c)
		online := hass.OnlineTopic("MTEC", "MTEC-TEST-001")
		all := []registers.Group{
			registers.GroupBase, registers.GroupConfig, registers.GroupDay, registers.GroupTotal, registers.GroupStatic,
			registers.GroupGrid, registers.GroupInverter, registers.GroupBackup, registers.GroupBattery, registers.GroupPV,
		}
		check := func(what string, up bool) {
			t.Helper()
			time.Sleep(10 * time.Second)
			synctest.Wait()
			if got := val(stub, online); got != up {
				t.Errorf("%s: online %v, want %v", what, got, up)
			}
			if got := last(stub, "MTEC/connected"); (got == "2") != up {
				t.Errorf("%s: connected %s", what, got)
			}
		}
		check("all answers", true)
		reader.fail(errException, registers.GroupConfig)
		before := count(stub, online)
		check("one group fails", true)
		reader.fail(errException, registers.GroupBase)
		reader.fail(nil, registers.GroupConfig)
		check("the base group fails", true)
		if n := count(stub, online); n != before {
			t.Errorf("online was published %d times more", n-before)
		}
		reader.fail(errException, all...)
		check("no answers", false)
		reader.fail(nil, all...)
		check("answers again", true)
		stop()
		<-ended
	})
}

// A lost answer closes the connection. The command waits for the next one.
func TestAWriteWaitsForTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, reader, stub, link := buildDeps(t, false)
		ended, stop := background(t, c)
		time.Sleep(5*time.Second + time.Millisecond) // just after the watchdog looked
		synctest.Wait()
		link.connected.Store(false)
		reader.failWrites(1<<30, modbus.ErrNotConnected)
		go func() {
			for !link.connected.Load() {
				time.Sleep(time.Millisecond)
			}
			reader.failWrites(0, nil)
		}()
		stub.deliver(setMode, []byte("Eco"))
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := reader.snapshotWrites(); len(got) != 1 {
			t.Errorf("writes %v, want the command once", got)
		}
		stop()
		<-ended
	})
}

// Every topic is keyed on the serial number: another inverter ends the bridge.
func TestAnotherInverterEndsTheBridge(t *testing.T) {
	for _, how := range []string{"after a reconnect", "on the same connection"} {
		t.Run(how, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, reader, stub, link := buildDeps(t, false)
				ended, stop := background(t, c)
				defer stop()
				time.Sleep(3 * time.Second)
				synctest.Wait()
				if how == "after a reconnect" {
					link.connected.Store(false)
				}
				reader.set(registers.GroupStatic, "serial_no", "OTHER")
				reader.set(registers.GroupBase, "grid_power", 4711)
				if how != "after a reconnect" {
					reader.set(registers.GroupBase, "grid_power", -500)
				}
				time.Sleep(10 * time.Second)
				synctest.Wait()
				select {
				case err := <-ended:
					if err == nil || !strings.Contains(err.Error(), "OTHER") {
						t.Errorf("Run returned %v, want an error that names the other serial number", err)
					}
				default:
					t.Error("the bridge goes on under the old serial number")
					stop()
					<-ended
				}
				if got := val(stub, baseStatus); got != -500.0 {
					t.Errorf("a value of the other inverter, %v, was published under the old serial number", got)
				}
				if got := val(stub, "MTEC/status/MTEC-TEST-001/static/serial_no"); got == "OTHER" {
					t.Error("the other serial number was published under the old one")
				}
			})
		})
	}
}

// At a reconnect every group is read again, not when its turn comes.
func TestAReconnectReadsEverything(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, reader, _, link := buildDeps(t, false)
		c.deps.Cfg.RefreshTotal = 3600
		ended, stop := background(t, c)
		time.Sleep(3 * time.Second)
		synctest.Wait()
		before := reader.reads(registers.GroupTotal)
		link.connected.Store(false)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if n := reader.reads(registers.GroupTotal); n != before+1 {
			t.Errorf("the totals were read %d times after the reconnect, want once", n-before)
		}
		stop()
		<-ended
	})
}

// virtualWithDir is a coordinator with the charge switch over a data
// directory.
func virtualWithDir(t *testing.T, dir string) (*Coordinator, *stubReader) {
	t.Helper()
	catalog, err := os.ReadFile("../../registers.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, reader, _, link := buildDepsWith(t, false, string(catalog), hass.DefaultVirtualSwitches(50, 50))
	link.confirm(c)
	c.deps.DataDir = dir
	return c, reader
}

// "On" after a restart finds the limit from before "off".
func TestTheFormerLimitSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	c, _ := virtualWithDir(t, dir)
	if err := c.tryInitFromStatic(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.applyVirtualSwitches("config", map[string]any{"charge_limit": 120.0})
	c.applyVirtualSwitches("config", map[string]any{"charge_limit": 0.0})

	c, reader := virtualWithDir(t, dir)
	if err := c.tryInitFromStatic(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.applyVirtualSwitches("config", map[string]any{"charge_limit": 0.0})
	if err := c.dispatchWrite(t.Context(), "charge_active", "1"); err != nil {
		t.Fatal(err)
	}
	if w := reader.snapshotWrites(); len(w) != 1 || w[0].value != "120" {
		t.Errorf("writes %v, want the former 120", w)
	}

	// The limit of one inverter is none for another.
	c, reader = virtualWithDir(t, dir)
	reader.set(registers.GroupStatic, "serial_no", "OTHER")
	if err := c.tryInitFromStatic(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.dispatchWrite(t.Context(), "charge_active", "1"); err != nil {
		t.Fatal(err)
	}
	if w := reader.snapshotWrites(); len(w) != 1 || w[0].value != "50" {
		t.Errorf("writes %v for another inverter, want the configured 50", w)
	}
}

// An inverter replaced while the bridge was stopped is shown as away, once.
func TestAReplacedInverterIsShownAsAway(t *testing.T) {
	dir := t.TempDir()
	start := func(serial string, brokerErr error) *stubMQTT {
		c, reader, stub, _ := buildDeps(t, false)
		c.deps.DataDir = dir
		reader.set(registers.GroupStatic, "serial_no", serial)
		reader.groupData[registers.GroupBase] = map[string]any{"grid_power": 1}
		stub.publishErr = brokerErr
		ended, stop := background(t, c)
		waitFor(t, "a read", func() bool { return reader.reads(registers.GroupBase) > 0 })
		time.Sleep(20 * time.Millisecond)
		stop()
		<-ended
		return stub
	}
	oldOnline := hass.OnlineTopic("MTEC", "MTEC-TEST-001")
	start("MTEC-TEST-001", nil)
	// What the broker did not take is made up by the next start.
	start("NEW", errInjected{})
	if got := val(start("NEW", nil), oldOnline); got != false {
		t.Errorf("online of the former inverter: %v, want false", got)
	}
	if n := count(start("NEW", nil), oldOnline); n != 0 {
		t.Errorf("the former inverter was written again %d times; another bridge may serve it now", n)
	}
}

// A write that waits for its turn while the connection is lost must not go out
// on the next one, where another inverter may answer.
// Bite: no lock around `confirmed` in the watchdog.
func TestNoNewConnectionDuringAWrite(t *testing.T) {
	oldTick := watchdogTick
	watchdogTick = time.Millisecond
	t.Cleanup(func() { watchdogTick = oldTick })
	c, _, _, link := buildDeps(t, false)
	link.confirm(c)
	ctx, cancel := context.WithCancel(t.Context())
	over := make(chan struct{})
	err := c.writeConfirmed(func() error {
		link.connected.Store(false)
		go func() { defer close(over); _ = c.modbusWatchdog(ctx) }()
		time.Sleep(50 * time.Millisecond)
		if n := link.connectCalls.Load(); n != 0 {
			t.Errorf("connected %d times during the write", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new connection", func() bool { return link.connectCalls.Load() > 0 })
	cancel()
	<-over
}

// A record that cannot be read stays for whoever wants to look at it.
func TestAnUnreadableRecordIsKept(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "evcc-batterymode-MTEC-TEST-001.json")
	if err := os.WriteFile(file, []byte(`{"version":9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(dir, ".evcc-batterymode-123.tmp")
	if err := os.WriteFile(left, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(left, old, old); err != nil {
		t.Fatal(err)
	}
	c, _, _, _ := restartEVCC(t, dir, 257)
	c.loadEVCC("MTEC-TEST-001")
	c.updateEVCC(func(*evccRecord) {})
	if b, err := os.ReadFile(file + ".unreadable"); err != nil || string(b) != `{"version":9}` {
		t.Errorf("the record: %q, %v", b, err)
	}
	if _, err := os.Stat(left); err == nil {
		t.Error("the temporary file of a killed save is still there")
	}
}

// A command that waited too long is not carried out: the situation it was
// meant for is over.
func TestAnOldCommandIsDropped(t *testing.T) {
	c, reader, stub, clock := buildEVCC(t, 257)
	fastEVCC(t)
	stop := startRun(t, c, stub)
	defer stop()
	reading, release := make(chan struct{}, 8), make(chan struct{})
	reader.mu.Lock()
	reader.beforeRead = func(string) { reading <- struct{}{}; <-release }
	reader.mu.Unlock()
	stub.deliver(evccModeTopic, []byte("charge")) // holds the worker
	<-reading
	stub.deliver(setMode, []byte("Eco"))
	time.Sleep(50 * time.Millisecond) // through the command router
	clock.advance(3 * time.Minute)
	stub.deliver(setMode, []byte("General"))
	time.Sleep(50 * time.Millisecond)
	close(release)
	waitFor(t, "the newer command", func() bool {
		w := reader.snapshotWrites()
		return len(w) > 0 && w[len(w)-1].value == "General"
	})
	for _, w := range reader.snapshotWrites() {
		if w.value == "Eco" {
			t.Error("a command three minutes old was carried out")
		}
	}
}

// What evcc sends while the inverter is not read yet is carried out then.
func TestAnEVCCCommandDuringTheStart(t *testing.T) {
	fastEVCC(t)
	old := staticRetry
	staticRetry = 5 * time.Millisecond
	t.Cleanup(func() { staticRetry = old })
	dir := t.TempDir()
	chargeThenStop(t, dir)
	c, reader, stub, _ := restartEVCC(t, dir, 259)
	reader.fail(errException, registers.GroupStatic)
	_, stop := background(t, c)
	defer stop()
	waitFor(t, "a read", func() bool { return reader.reads(registers.GroupStatic) > 0 })
	shown := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(shown) {
		stub.mu.Lock()
		_, up := stub.handlers["MTEC/set/+/evcc/+/+"]
		stub.mu.Unlock()
		if up {
			break
		}
		time.Sleep(time.Millisecond)
	}
	stub.deliver(evccModeTopic, []byte("normal"))
	time.Sleep(20 * time.Millisecond)
	reader.fail(nil, registers.GroupStatic)
	waitFor(t, "the inverter's own mode", func() bool { return reader.modeRegister() == 257 })
}

// A firmware update while the bridge runs reaches the device in Home
// Assistant.
func TestAFirmwareUpdateReachesTheDocument(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, reader, stub, _ := buildDeps(t, true)
		c.deps.Cfg.HASSBirthGracetime = 0
		ended, stop := background(t, c)
		time.Sleep(20 * time.Second)
		synctest.Wait()
		reader.set(registers.GroupStatic, "firmware_version", "01 28 00 00  03 04 05 06")
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if doc := last(stub, deviceDoc); !strings.Contains(doc, "V1.28") {
			t.Errorf("the document does not name the new firmware (%d documents)", count(stub, deviceDoc))
		}
		stop()
		<-ended
	})
}

// With EVCC_ENABLE off the profile's last values do not stay as live ones.
func TestSwitchedOffEVCCTopicsAreCleared(t *testing.T) {
	c, _, stub, _ := buildDeps(t, false)
	_, stop := background(t, c)
	defer stop()
	waitFor(t, "a value", func() bool { return last(stub, baseStatus) != "" })
	cleared := func(topic string) bool { return count(stub, topic) == 1 && last(stub, topic) == "" }
	waitFor(t, "the empty battery mode", func() bool { return cleared(evccBase + "battery/batterymode") })
}
