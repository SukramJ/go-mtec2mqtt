// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-mtec2mqtt Authors.

package coordinator

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	bridgeui "github.com/SukramJ/go-bridgeui"
	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-mtec2mqtt/internal/hass"
	"github.com/SukramJ/go-mtec2mqtt/internal/registers"
)

// WebDeviceID is the dashboard's device ID of the inverter until its
// serial is known (internal/web).
const WebDeviceID = "inverter"

// Onboarding offers the device actions of the diagnostics section for the
// one inverter: the device profile is the register catalogue with each
// register's last value and what the bridge makes of it, the learn
// recording follows the same values from poll to poll. Both only read
// what the polls already read: no extra request, no unknown register. It
// satisfies go-bridgeui's Onboarding.
type Onboarding struct{ c *Coordinator }

// Onboarding returns the coordinator's device actions.
func (c *Coordinator) Onboarding() *Onboarding { return &Onboarding{c: c} }

func (o *Onboarding) check(device string) error {
	if device == WebDeviceID {
		return nil
	}
	if tp, ok := o.c.loadTopicParts(); ok && device == tp.serial {
		return nil
	}
	return fmt.Errorf("%w: %s", bridgeui.ErrUnknownDevice, device)
}

// DeviceProfile reads the inverter's profile from the last polls.
func (o *Onboarding) DeviceProfile(ctx context.Context, device string) (string, diagreport.DeviceProfile, error) {
	rec := diagreport.FromContext(ctx)
	if err := o.check(device); err != nil {
		o.c.identify(rec) // the report of a refusal has them too
		return "", diagreport.DeviceProfile{}, err
	}
	model, p := o.profile(rec)
	return model, p, nil
}

// profile builds the profile and names the identifiers in rec. Every
// Modbus register of the catalogue is a capability: curated when it is
// polled (a Home Assistant entity, or MQTT only), skipped when it is not polled or asks for a
// platform the builder does not emit, unknown when the inverter reported
// a value its value items have no label for (value-unmapped). A polled
// register without Home Assistant hints is curated too: registers.yaml
// publishes it on MQTT only on purpose, so it
// is no gap of the mapping. The computed pseudo-registers are the bridge's, not the device's, and are
// left out.
func (o *Onboarding) profile(rec *diagreport.Recorder) (string, diagreport.DeviceProfile) {
	c := o.c
	c.identify(rec)
	c.diag.mu.Lock()
	serial, firmware, equipment := c.diag.serial, c.diag.firmware, c.diag.equipment
	values := maps.Clone(c.diag.values)
	unmapped := maps.Clone(c.diag.unmapped)
	c.diag.mu.Unlock()

	p := diagreport.DeviceProfile{
		Identity: []diagreport.Attr{
			{Key: "brand", Value: "M-TEC"},
			{Key: "model", Value: equipment},
			{Key: "firmware", Value: firmware},
			{Key: "serial", Value: serial},
			{Key: "registers", Value: strconv.Itoa(len(c.deps.Catalog.All))},
		},
		Known: equipment != "" && equipment != "unknown",
	}
	for _, r := range c.deps.Catalog.All {
		if !r.IsModbus() {
			continue
		}
		p.Capabilities = append(p.Capabilities, o.capability(r, values, unmapped))
	}
	return c.model(), p
}

// capability is one register of the profile.
func (o *Onboarding) capability(r *registers.Register, values, unmapped map[string]string) diagreport.Capability {
	key := outputKeyOf(r)
	cp := diagreport.Capability{
		Key: r.Key, Name: r.Name, Type: string(r.Type), Access: "read", Unit: r.Unit, Value: values[key],
	}
	if r.Writable {
		cp.Access = "readwrite"
	}
	for _, code := range slices.Sorted(maps.Keys(r.HassValueItems)) {
		cp.Values = append(cp.Values, r.HassValueItems[code])
	}
	platforms := entityPlatforms(r)
	switch {
	case r.Group == "":
		cp.Coverage, cp.Reason = diagreport.CoverageSkipped, "not polled: no group in registers.yaml"
	case unmapped[key] != "":
		cp.Coverage = diagreport.CoverageUnknown
		cp.Mapping = string(r.Group) + "/" + key
		cp.Reason = "value " + unmapped[key] + " has no entry in hass_value_items"
	case !r.HasHassHints():
		cp.Coverage, cp.Mapping = diagreport.CoverageCurated, string(r.Group)+"/"+key+" (mqtt only)"
	case platforms == nil:
		cp.Coverage, cp.Reason = diagreport.CoverageSkipped, "hass_component_type "+r.HassComponentType+" is not a platform the builder emits"
	default:
		cp.Coverage, cp.Mapping = diagreport.CoverageCurated, string(r.Group)+"/"+key
	}
	if o.c.deps.HASS != nil && r.HasHassHints() && cp.Coverage != diagreport.CoverageSkipped {
		for _, pl := range platforms {
			cp.Entities = append(cp.Entities, diagreport.Entity{
				Platform: string(pl), ObjectID: key, DeviceClass: r.HassDeviceClass,
			})
		}
	}
	return cp
}

// entityPlatforms are the Home Assistant platforms a polled register with
// hints becomes (hass.NewEntities); nil for a platform the builder does
// not emit.
func entityPlatforms(r *registers.Register) []hass.Platform {
	platform := hass.PlatformSensor
	if r.HassComponentType != "" {
		platform = hass.Platform(r.HassComponentType)
	}
	switch platform {
	case hass.PlatformSensor, hass.PlatformBinarySensor:
		return []hass.Platform{platform}
	case hass.PlatformNumber, hass.PlatformSelect:
		return []hass.Platform{platform, hass.PlatformSensor}
	case hass.PlatformSwitch:
		return []hass.Platform{platform, hass.PlatformBinarySensor}
	default:
		return nil
	}
}

// outputKeyOf is the key a register's value carries: its MQTT suffix, or
// its name without one.
func outputKeyOf(r *registers.Register) string {
	if r.MQTT != "" {
		return r.MQTT
	}
	return r.Name
}

// Watch feeds the polls' value changes into a learn recording. The
// recording reads at the poll cadence (REFRESH_NOW for the live groups)
// and adds no request of its own: the inverter's pacing stays the
// bridge's.
func (o *Onboarding) Watch(_ context.Context, device string, rec *diagreport.Recorder) ([]diagreport.Attr, time.Duration, func(), error) {
	if err := o.check(device); err != nil {
		return nil, 0, nil, err
	}
	c := o.c
	c.identify(rec)
	rec.SetModel(c.model())
	c.diag.mu.Lock()
	values := maps.Clone(c.diag.values)
	c.diag.mu.Unlock()
	baseline := make([]diagreport.Attr, 0, len(values))
	for _, k := range slices.Sorted(maps.Keys(values)) {
		baseline = append(baseline, diagreport.Attr{Key: k, Value: values[k]})
	}
	stop := c.watch(func(changes []valueChange) {
		for _, ch := range changes {
			rec.Change(ch.key, ch.from, ch.to)
		}
	})
	return baseline, c.deps.Cfg.RefreshNowDuration(), stop, nil
}
