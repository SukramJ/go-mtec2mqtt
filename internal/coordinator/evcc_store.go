// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/SukramJ/go-mtec2mqtt/internal/evcc"
)

// evccRecordVersion is the version of the battery mode file.
const evccRecordVersion = 1

// evccRecord is what the bridge must not forget about a battery mode it put
// the inverter into. It is kept in <data>/evcc-batterymode-<serial>.json and
// written before the inverter is.
type evccRecord struct {
	Version int    `json:"version"`
	Serial  string `json:"serial"`
	// Wanted is the battery mode last accepted, from evcc or by the
	// timeout; "" before the first one.
	Wanted evcc.Mode `json:"wanted,omitempty"`
	// Applied is the battery mode last confirmed; "" before the first one
	// and while one is sent but not confirmed.
	Applied evcc.Mode `json:"applied,omitempty"`
	// Restore is the operation mode the inverter had before the hold or
	// charge. It is set as long as that is owed to the inverter.
	Restore *int `json:"restore,omitempty"`
	// Sent lists the operation modes the bridge sent since: the one in
	// force, and before a confirmation the one that may be. A mode that is
	// neither was chosen by somebody else. Set together with Restore.
	Sent []int `json:"sent,omitempty"`
	// OriginUnknown says that the bridge started without a record and has not
	// seen the inverter in a mode other than Economic and UPS since: it was in
	// one of them, or its mode could not be read. Nobody can tell then whether
	// the operator or an earlier run chose it.
	OriginUnknown bool `json:"origin_unknown,omitempty"`
	// LastCommand is when a battery mode command last arrived.
	LastCommand time.Time `json:"last_command,omitzero"`
}

// held reports whether the inverter is owed its own operation mode.
func (r *evccRecord) held() bool { return r.Restore != nil }

func (r *evccRecord) validate(serial string) error {
	code := func(n int) bool { return n >= 0 && n <= 0xFFFF }
	mode := func(m evcc.Mode) bool { return m == "" || slices.Contains(evcc.Modes(), m) }
	switch {
	case r.Version != evccRecordVersion:
		return fmt.Errorf("version %d, want %d", r.Version, evccRecordVersion)
	case r.Serial != serial:
		return errors.New("it belongs to another inverter")
	case !mode(r.Wanted) || !mode(r.Applied):
		return fmt.Errorf("unknown battery mode %q or %q", r.Wanted, r.Applied)
	case r.held() != (len(r.Sent) > 0):
		return errors.New("restore and sent do not belong together")
	case r.held() && !code(*r.Restore), slices.ContainsFunc(r.Sent, func(n int) bool { return !code(n) }):
		return errors.New("an operation mode is not a register value")
	case !r.held() && r.Applied != "" && r.Applied != evcc.ModeNormal:
		return fmt.Errorf("battery mode %q without a mode to restore", r.Applied)
	}
	return nil
}

// evccRecordPath is the file for one inverter in dir, "" without a dir.
func evccRecordPath(dir, serial string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "evcc-batterymode-"+url.PathEscape(serial)+".json")
}

// loadEVCCRecord reads the record at path. A missing file is no error and
// gives ok false.
func loadEVCCRecord(path, serial string) (rec evccRecord, ok bool, err error) {
	if path == "" {
		return evccRecord{}, false, nil
	}
	b, err := os.ReadFile(path) //nolint:gosec // G304: the operator's data directory.
	if errors.Is(err, fs.ErrNotExist) {
		return evccRecord{}, false, nil
	}
	if err != nil {
		return evccRecord{}, false, err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return evccRecord{}, false, fmt.Errorf("decode %s: %w", path, err)
	}
	if err := rec.validate(serial); err != nil {
		return evccRecord{}, false, fmt.Errorf("%s: %w", path, err)
	}
	return rec, true, nil
}

// saveEVCCRecord replaces the record at path atomically, readable by the
// bridge's user only, creating the directory when needed.
func saveEVCCRecord(path string, rec *evccRecord) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".evcc-batterymode-*.tmp") // mode 0600
	if err != nil {
		return err
	}
	// Nothing is left to remove after the rename.
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(append(b, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
