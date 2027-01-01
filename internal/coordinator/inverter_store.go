// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"sukramj.dev/go-hamqtt/publisher"

	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
)

// inverterRecordVersion is the version of the inverter file.
const inverterRecordVersion = 1

// inverterRecord is what the bridge remembers about the inverter across a
// restart, in <data>/inverter-<MQTT_TOPIC>.json. The file goes by the topic,
// not by the serial number: it is how a run learns which one the run before
// served. Two bridges cannot share a topic, which is their MQTT client id too.
type inverterRecord struct {
	Version int    `json:"version"`
	Serial  string `json:"serial"`
	// LastActive is the last limit other than 0 per register, for the
	// charge/discharge switches.
	LastActive map[string]float64 `json:"last_active,omitempty"`
	// Former lists the serial numbers served before whose `online` item is not
	// yet set to false.
	Former []string `json:"former,omitempty"`
}

// inverterMemory is the record and its file.
type inverterMemory struct {
	mu   sync.Mutex
	path string // "" without a data directory
	rec  inverterRecord
	// failed says that the last attempt to store it failed.
	failed bool
}

// loadMemory takes up what the run before remembered. An inverter that was
// replaced meanwhile becomes a former one.
func (c *Coordinator) loadMemory(serial string) {
	m := &c.memory
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rec = inverterRecord{Version: inverterRecordVersion, Serial: serial}
	if c.deps.DataDir == "" {
		return
	}
	m.path = filepath.Join(c.deps.DataDir, "inverter-"+url.PathEscape(c.deps.Cfg.MQTTTopic)+".json")
	before, err := loadInverterRecord(m.path)
	if err != nil {
		c.deps.Logger.Warn("coordinator.inverter_state_ignored", slog.String("err", err.Error()))
		c.setAside(m.path, err)
	}
	m.rec.Former = before.Former
	if before.Serial == serial {
		m.rec.LastActive = before.LastActive
	} else if before.Serial != "" {
		m.rec.Former = append(m.rec.Former, before.Serial)
	}
	m.rec.Former = slices.DeleteFunc(m.rec.Former, func(s string) bool { return s == serial || !isTopicSafe(s) })
	if before.Serial != serial {
		c.saveMemoryLocked()
	}
	c.lastActiveMu.Lock()
	defer c.lastActiveMu.Unlock()
	for key, v := range m.rec.LastActive {
		if v > 0 {
			c.lastActive[key] = v
		}
	}
}

func loadInverterRecord(path string) (inverterRecord, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the operator's data directory.
	if errors.Is(err, fs.ErrNotExist) {
		return inverterRecord{}, nil
	}
	if err != nil {
		return inverterRecord{}, err
	}
	var rec inverterRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return inverterRecord{}, fmt.Errorf("decode %s: %w", path, err)
	}
	if rec.Version != inverterRecordVersion {
		return inverterRecord{}, fmt.Errorf("%s: version %d, want %d", path, rec.Version, inverterRecordVersion)
	}
	return rec, nil
}

// saveMemoryLocked stores the record. The caller holds memory.mu.
func (c *Coordinator) saveMemoryLocked() {
	m := &c.memory
	if m.path == "" {
		return
	}
	b, err := json.MarshalIndent(&m.rec, "", "  ")
	if err == nil {
		err = replaceFile(m.path, append(b, '\n'))
	}
	if err != nil && !m.failed {
		c.deps.Logger.Warn("coordinator.inverter_state_not_stored", slog.String("err", err.Error()),
			slog.String("consequence", "after a restart a charge or discharge switch uses the configured limit"))
	}
	m.failed = err != nil
}

// rememberActive keeps the limit a switch restores. It is stored when it
// changes, and again with every poll while that fails.
func (c *Coordinator) rememberActive(key string, val float64) {
	c.lastActiveMu.Lock()
	c.lastActive[key] = val
	c.lastActiveMu.Unlock()
	m := &c.memory
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rec.Serial == "" || (m.rec.LastActive[key] == val && !m.failed) {
		return
	}
	if m.rec.LastActive == nil {
		m.rec.LastActive = map[string]float64{}
	}
	m.rec.LastActive[key] = val
	c.saveMemoryLocked()
}

// retireFormer sets the `online` item of an inverter served before to false.
// Its last run ended with true, so it would show its last values as live. Once
// the broker has it the serial is forgotten: another bridge may serve that
// inverter later.
func (c *Coordinator) retireFormer(ctx context.Context) {
	tp, ok := c.loadTopicParts()
	if !ok || (c.deps.BrokerConnected != nil && !c.deps.BrokerConnected()) {
		return
	}
	m := &c.memory
	m.mu.Lock()
	defer m.mu.Unlock()
	left := slices.DeleteFunc(slices.Clone(m.rec.Former), func(serial string) bool {
		topic := hass.OnlineTopic(tp.root, serial)
		_, err := c.deps.StatePlane.PublishStatus(ctx, topic, publisher.Observation{Value: false, At: c.deps.Now()})
		if err != nil {
			c.deps.Logger.Log(ctx, c.publishLevel(), "coordinator.publish_failed", slog.String("topic", topic), slog.String("err", err.Error()))
			return false
		}
		c.deps.Logger.Info("coordinator.former_inverter_offline", slog.String("serial", serial))
		return true
	})
	if len(left) != len(m.rec.Former) {
		m.rec.Former = left
		c.saveMemoryLocked()
	}
}

// --- files -----------------------------------------------------------------

// tempPrefix marks the files replaceFile writes before the rename.
const tempPrefix = "."

// replaceFile replaces the file at path atomically, readable by the bridge's
// user only, creating the directory when needed.
func replaceFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	kind, _, _ := strings.Cut(filepath.Base(path), "-")
	tmp, err := os.CreateTemp(dir, tempPrefix+kind+"-*.tmp") // mode 0600
	if err != nil {
		return err
	}
	// Nothing is left to remove after the rename.
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// The rename itself has to survive a power cut too. Some file systems
	// cannot sync a directory; the file is in place all the same.
	if d, err := os.Open(dir); err == nil { //nolint:gosec // G304: the operator's data directory.
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// leftoverAge is how old a temporary file is before it counts as left behind.
const leftoverAge = time.Minute

// removeLeftovers removes the temporary files of saves that were killed.
func removeLeftovers(dir string) {
	if dir == "" {
		return
	}
	for _, kind := range []string{"evcc", "inverter"} {
		files, _ := filepath.Glob(filepath.Join(dir, tempPrefix+kind+"-*.tmp"))
		for _, f := range files {
			if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) > leftoverAge {
				_ = os.Remove(f)
			}
		}
	}
}

// setAside renames a file whose content cannot be used, so that the next save
// does not destroy it. One that could not even be read stays.
func (c *Coordinator) setAside(path string, err error) {
	if _, io := errors.AsType[*fs.PathError](err); io {
		return
	}
	if err := os.Rename(path, path+".unreadable"); err == nil {
		c.deps.Logger.Warn("coordinator.state_set_aside", slog.String("path", path+".unreadable"))
	}
}
