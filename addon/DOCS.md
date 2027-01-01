# go-mtec2mqtt add-on

## Quickstart

For a standard Home Assistant install with the Mosquitto broker, only one
option is required:

1. Set **`modbus_ip`** to your M-TEC inverter's Modbus gateway address (the
   "espressif" module on your LAN).
2. Leave **`mqtt_server` empty** — the add-on auto-connects to the Home
   Assistant MQTT broker (like zigbee2mqtt), and `hass_enable` is on by
   default, so entities appear automatically via MQTT discovery.
3. **Start** the add-on and open its **Web UI** to watch live register values.

Switch on **Watchdog** on the add-on's page, so that Home Assistant starts the
add-on again after a crash.

Everything else has sensible defaults; use the reference below to fine-tune.

## Options reference

| Option | Type | Default | Description |
| --- | --- | --- | --- |
| `modbus_ip` | str | `0.0.0.0` | IP / hostname of the M-TEC "espressif" Modbus TCP gateway. **Required** — set this to your inverter's address. The add-on still starts with the placeholder (the web UI stays reachable) but shows the inverter as disconnected until a real address is entered. |
| `modbus_port` | int | `502` | Modbus TCP port. `502` for firmware ≥ V27.52.4.0. |
| `modbus_slave` | int | `247` | Modbus slave / unit id, 0–255 (usually no change required). If the gateway times out on 247, try `252`, the other common default. |
| `modbus_timeout` | int | `5` | Modbus response timeout in seconds. |
| `mqtt_server` | str | `""` | MQTT broker hostname. **Leave empty** to auto-use the Home Assistant MQTT broker (the configured MQTT integration / `core-mosquitto`). Set a value only to point at a different broker. |
| `mqtt_port` | int | `1883` | MQTT broker port. Only used when `mqtt_server` is set; the auto-detected broker brings its own port. |
| `mqtt_login` | str | `""` | MQTT username. Only used when `mqtt_server` is set (auto-detect supplies credentials). |
| `mqtt_password` | password | `""` | MQTT password. Only used when `mqtt_server` is set. |
| `mqtt_tls` | bool | `false` | Connect to `mqtt_server` via TLS (`tls://`). Set `mqtt_port` to the broker's TLS port as well (usually `8883`). The auto-detected Home Assistant broker switches TLS on by itself when it reports it. |
| `mqtt_tls_ca` | str | `""` | Path of a PEM CA bundle to verify the broker against, for a broker whose certificate your own CA issued — e.g. `/ssl/ca.crt` or `/share/mqtt/ca.crt` (`/ssl` and `/share` are mapped read-only). Applies to an explicit and to the auto-detected broker. Empty = system roots. |
| `mqtt_tls_insecure` | bool | `false` | **Dangerous**: do not verify the broker certificate at all. Prefer `mqtt_tls_ca`; the two cannot be combined. |
| `mqtt_topic` | str | `MTEC` | Instance name, the first level of every MQTT topic (`<name>/status/…`, `<name>/connected`, …). **The name is the only thing that keeps two instances on one broker apart**: two add-on instances (two inverters) need two different names. |
| `mqtt_maintenance` | bool | `true` | mqtt-smarthome maintenance topics: `<name>/maintenance/set/loglevel` and the retained `<name>/maintenance/stats`. Anyone who may publish on the broker can change the log level — see *MQTT topics* below. The restart command is refused in the add-on; restart the add-on from Home Assistant. `<name>/maintenance/set/report` (any payload) cuts the inverter's device profile report; the retained `<name>/maintenance/report` carries the head of the newest diagnostic report for a notification. |
| `mqtt_stats_interval` | int | `60` | Seconds between `<name>/maintenance/stats`; `0` switches them off. |
| `hass_enable` | bool | `true` | Publish Home Assistant MQTT discovery so entities appear automatically. On by default — leave enabled for the normal HA experience; disable only to manage entities manually. |
| `hass_birth_topic` | str | `""` | Where Home Assistant announces itself (its MQTT birth message). Empty means Home Assistant's default `homeassistant/status`, whatever the discovery prefix. Set it only if you changed the birth topic in the MQTT integration's options. |
| `hass_unique_id_include_serial` | bool | `false` | Put the inverter's serial number into the `unique_id` of every entity. Needed on every instance as soon as two of them feed one Home Assistant. Decide before the first start: Home Assistant treats a changed `unique_id` as a new entity, and the old one stays behind with its history. |
| `device_name` | str | `""` | Optional friendly name for this inverter. When set, it becomes the Home Assistant device name (instead of the generic "MTEC EnergyButler") and is slugged into every entity's entity-id seed, so HA seeds fresh entity ids like `sensor.<device_name>_grid_power` — handy to tell multiple inverters apart. The seed is the slugified English register name, never the localised display name, so entity ids stay language-independent; only the display name follows `language`. The entity `unique_id` is left unchanged, so enabling this on an existing install does not orphan established entities; only newly created ones pick up the nicer id. Leave empty to keep the previous behaviour. MQTT topics also stay keyed on the inverter serial. |
| `language` | list(en\|de) | `en` | UI / entity naming language. Entity ids stay language-independent, so switching never re-creates entities. |
| `web_enable` | bool | `true` | Enable the diagnostic web UI (required for the Ingress panel). |
| `web_user` | str | — | User the web UI asks for. Only together with `web_password`; see *Web UI by a mapped port* below. |
| `web_password` | password | — | Password the web UI asks for. Only together with `web_user`. |
| `charge_active_value` | int | `50` | Amperage written to the charge-limit register when the "Charge active" switch is first turned on (native register unit). At most 200 A is written. |
| `discharge_active_value` | int | `50` | Amperage written to the discharge-limit register when the "Discharge active" switch is first turned on. At most 200 A is written. |
| `evcc_enable` | bool | `false` | Publish the shared [evcc profile](https://github.com/SukramJ/go-mtec2mqtt/blob/main/docs/evcc.md): grid, PV and battery meters for evcc and its battery mode command. |
| `evcc_batterymode_timeout` | int | `0` | Seconds after which a battery held or charging by evcc returns to normal unless evcc re-sends the mode; `0` = off. |
| `debug` | bool | `false` | Verbose debug logging. |

Fixed by the add-on (not user-configurable): the web UI binds to `0.0.0.0:8080`
for Ingress, and `hass_base_topic` stays at Home Assistant's default
(`homeassistant`). The refresh intervals use the daemon
defaults; run the standalone binary / Docker image if you need to tune those.

## Web UI by a mapped port

Without a password the web UI is served through the Home Assistant panel
(Ingress) only. A port assigned under *Network* then answers "this page does
not serve your address". To open the page by that port, set both `web_user`
and `web_password`; the panel then asks for them too. With only one of the two
set, the add-on does not start, and its log names `WEB_USER and WEB_PASSWORD`.

## MQTT topics

Since 2.0.0 the add-on follows the
[mqtt-smarthome 2.0](https://github.com/mqtt-smarthome/mqtt-smarthome/blob/master/SPEC.md)
convention, `<name>/<function>/<item…>` with `<name>` = `mqtt_topic`:

| Up to 1.11 | Since 2.0.0 |
| --- | --- |
| `MTEC/<serial>/now-base/grid_power/state` = `-500` | `MTEC/status/<serial>/now_base/grid_power` = `{"val":-500,"ts":…,"lc":…}` |
| `MTEC/<serial>/config/grid_inject_switch/state` = `1` | `MTEC/status/<serial>/config/grid_inject_switch` = `{"val":true,…}` |
| `MTEC/<serial>/now-base/inverter_status/state` = `Netzbetrieb` | `MTEC/status/<serial>/now_base/inverter_status` = `{"val":"on-grid",…}` |
| `MTEC/<serial>/config/charge_limit/set` | `MTEC/set/<serial>/config/charge_limit` |
| `MTEC/bridge/status` = `online` / `offline` | `MTEC/connected` = `2` / `1` / `0` |
| — | `MTEC/status/<serial>/online`, `MTEC/info`, `MTEC/maintenance/…` |

Values are JSON numbers and booleans; enumerations carry their English
token, and Home Assistant still shows the labels of your language. Home
Assistant entities are unaffected — the same entities, ids and history,
re-pointed to the new topics — and are available only while the add-on is
connected **and** the inverter answers (`connected` = 2 and `online` =
true). Anything else reading the raw topics (Node-RED, dashboards, evcc)
must move to the new ones. Coming from a release before 2.0, run 2.2.0 once
first: it clears the retained topics of the old layout, 3.0.0 and later do not.

**Security:** anyone who may publish on the broker can change the log level
through `<name>/maintenance/set/loglevel`. The Mosquitto add-on is
authenticated; on a broker you cannot secure, set `mqtt_maintenance: false`.

## Home Assistant discovery

Discovery is published as **one retained device document** at
`homeassistant/device/<node-id>/config`. **Home Assistant 2024.11 or newer is
required.**

`<node-id>` is the inverter serial slugged: lower-cased, with every character
outside `a-z`, `0-9` and `-` folded to `_`. For an ordinary serial such as
`MT1234567890` that is `mt1234567890`. The add-on pins the discovery prefix to
Home Assistant's default (`homeassistant`), so only the node id varies — and
the add-on log prints the exact topic at start-up, as
`coordinator.discovery_bundle_built topic=…`. Take it from there rather than
composing it.

Releases up to 1.9.x published one message per entity
(`homeassistant/<platform>/MTEC_<key>/config`). Coming from one of them, run
2.2.0 once first: it retracts those configs, 3.0.0 and later do not, and Home
Assistant refuses either form while the other is still retained, with one
`WARNING [mqtt.entity] Received a conflicting MQTT discovery message` in its
log.

Nothing is re-keyed: every `unique_id` is unchanged, so entity names,
areas, icons, history and automations survive untouched.

Rolling back to an add-on version up to 1.9.x needs the document cleared
first, or the old version's per-entity configs are refused in the same way:

```bash
mosquitto_pub -h core-mosquitto -u <user> -P <password> \
  -t homeassistant/device/<node-id>/config -r -n
```

The Supervisor's Mosquitto broker is authenticated, so `-h` and `-u`/`-P` are
not optional here — use the same credentials the add-on is configured with (or
the Mosquitto add-on's own user). Copy the topic from the start-up log line
above.

## Diagnostic reports

The panel's **Diagnostics** section lists a report for every start, every
run of failed polls or reconnects and every refused or failed write — with
the debug log of exactly that operation, whether or not debug logging is
on, the Modbus requests (never a value written), and a diagnosis with what
to try. When the inverter does not answer under `modbus_slave`, the start
report names the unit id that does (unit-id probe). "Open issue" opens the
bug form prefilled and copies the report; with it, the debug log and the
register values are not needed. For a missing or wrong value, "Create
device profile" and a learn recording go into the *Device support* form.
The passwords are never in a report; the public variant hashes the
inverter's address and serial number, the broker, the accounts and the names
you gave the device and the instance. The newest 20 reports per kind are kept
in `/data/diagreports`.

## TLS / secure MQTT

The add-on speaks TLS to the broker (MQTT 5.0 by default):

- **Own broker:** set `mqtt_server`, `mqtt_tls: true` and `mqtt_port` to the
  TLS port (usually `8883`). The certificate is verified against the system
  roots.
- **Private CA:** copy the CA certificate (PEM) to `/ssl` or `/share` — for
  example with the Samba or File editor add-on — and set `mqtt_tls_ca` to its
  path, e.g. `/ssl/ca.crt`. A missing or unusable file stops the add-on at
  start with the file named in the log.
- **Auto-detected broker:** with `mqtt_server` empty the add-on uses the Home
  Assistant MQTT service and connects via TLS when that service reports it;
  `mqtt_tls_ca` / `mqtt_tls_insecure` apply to it too. The Supervisor's
  Mosquitto add-on is reached on the internal network, where the traffic does
  not leave the host.
- `mqtt_tls_insecure` skips certificate verification entirely. Use it only for
  a broker you control and only when a CA file is not an option; it cannot be
  combined with `mqtt_tls_ca`.

The standalone binary and the Docker image use the same settings as
`MQTT_TLS`, `MQTT_TLS_CA` and `MQTT_TLS_INSECURE` (env `MTEC_MQTT_TLS…`).
`MQTT_SSL` / `MQTT_SSL_INSECURE` were renamed; a configuration that still sets
them is refused at start.
