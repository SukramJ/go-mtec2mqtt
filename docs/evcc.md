# evcc

go-mtec2mqtt exposes the **shared evcc profile** — one MQTT surface that
[go-keba2mqtt](https://github.com/SukramJ/go-keba2mqtt), go-mtec2mqtt and
[go-zendure2mqtt](https://github.com/SukramJ/go-zendure2mqtt) implement
identically, so an `evcc.yaml` reads the same for every device. evcc reads
the Energybutler as three `custom` meters — grid, PV and battery — and
controls the battery over MQTT, while the bridge stays the inverter's only
Modbus client.

Enable it with `EVCC_ENABLE: true` (env `MTEC_EVCC_ENABLE`, add-on option
`evcc_enable`). The snippet below is checked against evcc 0.321.

## Topics

```
<name>/status/<serial>/evcc/<role>/<key>    {"val": …, "ts": …, "lc": …}   retained
<name>/set/<serial>/evcc/<role>/<key>       plain value (or {"val": …})
```

`<name>` is `MQTT_TOPIC` (`mtec`), `<serial>` the inverter serial number (in
the log at start-up, `coordinator.static_initialised serial=…`). evcc reads
every status value with `jq: .val`.

| Status key | Unit | Source | Meaning |
| --- | --- | --- | --- |
| `grid/power` | W | `grid_power`, negated | positive while importing |
| `grid/power_l1..l3` | W | `grid_a/b/c`, negated | per phase, same sign |
| `grid/energy` | kWh | `grid_purchase_total` | imported |
| `grid/returnenergy` | kWh | `grid_feed_total` | exported |
| `pv/power` | W | `pv` | production |
| `pv/energy` | kWh | `pv_total` | produced |
| `battery/power` | W | `battery` | positive while discharging |
| `battery/soc` | % | `battery_soc` | state of charge |
| `battery/minsoc` | % | `on_grid_soc_limit` | the on-grid battery end SOC (register 52503), the lowest charge the inverter discharges to |
| `battery/energy` | kWh | `battery_discharge_total` | discharged |
| `battery/returnenergy` | kWh | `battery_charge_total` | charged |
| `battery/batterymode` | — | — | `normal`, `holddischarge` or `charge` as last carried out; `unknown` while the bridge cannot tell (below) |

Each value is published with the read of its source register: power and
state of charge every `REFRESH_NOW` (10 s), the phase powers in the
secondary rotation, the minimum SOC every `REFRESH_CONFIG` (30 s), the
energy counters every `REFRESH_TOTAL` (300 s). Like
every status item, a value is written only when it changes.

| Command key | Payload | Effect |
| --- | --- | --- |
| `battery/batterymode` | `1`/`normal`, `2`/`holddischarge`, `3`/`charge` | `holddischarge` switches the inverter to *Economic mode* (258 in register 50000), `charge` to *UPS mode* (259); `normal` restores the operation mode the inverter had before |

`hold`, evcc's name for `holddischarge` before 0.320, is still accepted.
evcc's `holdcharge` (4) and `discharge` (5) have no inverter mode and are
refused; the snippet's `batterymodes` tells evcc so. evcc (since 0.316)
cannot ask an MQTT setter which modes it supports and refuses a
`batterymode` without that list.

The mapping follows evcc's own `solinteg-gen3` template. Neither that template
nor what the inverter does in the two modes is recorded in this repository, so
it is not verified here that *Economic mode* stops the discharge and *UPS mode*
charges from the grid; check it once on your inverter. The bridge reads the operation mode before every
change, writes only when it differs, and ignores a re-sent unchanged mode.

**The way back to normal.** Before the bridge writes `holddischarge` or
`charge`, it stores the operation mode the inverter was in, the wanted mode
and the time of the command in the data directory
(`evcc-batterymode-<serial>.json` in `/data` of the add-on, in
`$MTEC_DATA_DIR`, else in `$XDG_STATE_HOME/mtec2mqtt` or
`~/.local/state/mtec2mqtt`). So `normal` finds the way back after a restart
and after a write whose answer was lost. A `normal` that fails is tried again
until it is carried out: as soon as the inverter is reachable again, and at
most a minute apart otherwise, whatever `EVCC_BATTERYMODE_TIMEOUT` says. A mode
that arrives before the inverter was first read waits for it.

**Your own choice stays.** `normal` writes only while the inverter is in an
operation mode the bridge itself sent. If you choose another one during a hold
or charge (in the M-TEC app or with `mode`), it stays, `normal` writes
nothing, and the next `holddischarge` or `charge` takes your mode as the one
to restore. A repeated, unchanged mode does not override it. The bridge cannot
see a choice of the very mode it sent: *UPS mode* during `charge` still ends
with `normal`. The same holds after a `normal` whose answer was lost: until the
bridge has carried it out, `batterymode` is `unknown`, and if you choose the
mode the bridge had sent in that time, the repeated `normal` ends it.

**Without a data directory** (or without permission to write there, which is
logged) all of this lives in memory and ends with a restart. A container needs
a volume and `MTEC_DATA_DIR`, or the file is lost with the container. If the
bridge starts without a stored state and finds *Economic* or *UPS mode*, it
cannot know who set it: `batterymode` is `unknown`, `normal` and
`EVCC_BATTERYMODE_TIMEOUT` leave the operation mode as it is, and you set it
back in Home Assistant (`mode`). The same holds for the first start of this
version during a hold, and while the operation mode cannot be read at such a
start. `unknown` ends when the bridge reads another mode.

So `batterymode` is `unknown` in three cases: a mode or the way back to normal
was sent and not confirmed; the bridge started without a stored state and found
*Economic* or *UPS mode*; or it started without one and could not read the
operation mode.

If you switch `EVCC_ENABLE` off while the battery is held or charging, the
next start returns it to normal.

`EVCC_BATTERYMODE_TIMEOUT` (seconds, default `0` = off; add-on option
`evcc_batterymode_timeout`) returns the battery to normal when `holddischarge` or
`charge` has not been re-sent for that long, so an evcc that stopped never
leaves the battery locked. The time goes on while the bridge is restarted
(with a data directory, see above). evcc sends a battery mode only when it changes;
the `watchdog` in the snippet below repeats it every half `timeout`. Set
`EVCC_BATTERYMODE_TIMEOUT` to at least twice the watchdog `timeout`, e.g.
`120`.

The web UI (and the add-on's Ingress panel) shows every value above in
its "evcc profile" section, so you can check what evcc will read without
an MQTT client.

## evcc.yaml

Replace `MTEC0123456789` with your inverter serial and `mtec` with your
`MQTT_TOPIC` if you changed it, and set `capacity` to your battery's usable
capacity in kWh — the inverter has no register for it, and evcc needs it
to plan with the battery.

```yaml
mqtt:
  broker: localhost:1883
  topic: evcc

meters:
  - name: grid
    type: custom
    power:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/grid/power
      jq: .val
    energy:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/grid/energy
      jq: .val
    returnenergy:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/grid/returnenergy
      jq: .val
    powers:
      - source: mqtt
        topic: mtec/status/MTEC0123456789/evcc/grid/power_l1
        jq: .val
      - source: mqtt
        topic: mtec/status/MTEC0123456789/evcc/grid/power_l2
        jq: .val
      - source: mqtt
        topic: mtec/status/MTEC0123456789/evcc/grid/power_l3
        jq: .val
  - name: pv
    type: custom
    power:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/pv/power
      jq: .val
    energy:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/pv/energy
      jq: .val
  - name: battery
    type: custom
    power:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/battery/power
      jq: .val
    soc:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/battery/soc
      jq: .val
    minsoc:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/battery/minsoc
      jq: .val
    capacity: 10.0 # kWh, your battery's usable capacity
    energy:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/battery/energy
      jq: .val
    returnenergy:
      source: mqtt
      topic: mtec/status/MTEC0123456789/evcc/battery/returnenergy
      jq: .val
    batterymode:
      source: watchdog
      timeout: 60s
      reset: ["1"]
      set:
        source: mqtt
        topic: mtec/set/MTEC0123456789/evcc/battery/batterymode
    batterymodes: ["normal", "holddischarge", "charge"]

site:
  title: Home
  meters:
    grid: grid
    pv:
      - pv
    battery:
      - battery
```

Leave out `batterymode` and `batterymodes` if evcc should only read the
battery. `minsoc` is the limit the inverter applies only while its on-grid
SOC limit switch (`on_grid_soc_switch`) is on; leave it out otherwise.

## Freshness and failure

- The snippet sets no `timeout` on the meters: the bridge publishes a value
  only when it changes, so a steady value (a battery at 100 %, no PV at
  night) would look outdated to evcc. Availability is `mtec/connected`
  instead: `2` while the bridge reaches the inverter, `1` when it does not,
  `0` when the bridge is down.
- If evcc stops while the battery is held or charging, the watchdog stops
  with it and `EVCC_BATTERYMODE_TIMEOUT` returns the battery to normal. With
  the default `0` the battery stays as it is until evcc sends `normal`.

## The shared profile

The same contract holds for all three bridges (go-keba2mqtt,
go-zendure2mqtt#66): the `evcc` item group, evcc's units and signs (power
positive = import / production / discharge / consumption), `EVCC_ENABLE`
off by default, idempotent commands, and a `docs/evcc.md` whose snippet is
checked against the topics the bridge really publishes
(`internal/evcc/docs_test.go`). Devices with several roles nest them one
level deeper (`evcc/grid/power`, `evcc/battery/soc`); a wallbox has one role
and publishes directly under `evcc/`.
