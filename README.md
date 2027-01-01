# go-mtec2mqtt

[![Open your Home Assistant instance and add this add-on repository.](https://my.home-assistant.io/badges/supervisor_add_addon_repository.svg)](https://my.home-assistant.io/redirect/supervisor_add_addon_repository/?repository_url=https%3A%2F%2Fgithub.com%2FSukramJ%2Fgo-mtec2mqtt)

A pure-Go bridge between an **M-TEC Energybutler** (hybrid PV / battery
inverter) and an **MQTT broker**, with optional **Home Assistant**
auto-discovery. It reads register data via Modbus TCP and publishes the
values for consumption by Home Assistant, evcc, or any other MQTT
consumer.

It started as a Go port of the Python
[`aiomtec2mqtt`](https://github.com/sukramj/aiomtec2mqtt) and keeps its
Home Assistant entities; its MQTT topics follow the
[mqtt-smarthome 2.0](https://github.com/mqtt-smarthome/mqtt-smarthome/blob/master/SPEC.md)
convention (see [MQTT topic layout](#mqtt-topic-layout)).

## Features

- Reads 86 registers from M-TEC Energybutler GEN3 inverters.
- Round-robin polling of secondary register groups (grid / inverter /
  backup / battery / PV), which keeps the number of requests per poll low.
- Computed pseudo-registers (`consumption`, `autarky_rate_*`,
  `own_consumption_*`, `api_date`) published alongside the raw values.
- Home Assistant MQTT auto-discovery for sensor / binary_sensor /
  number / select / switch entities.
- Writes back to the inverter on HA select / number / switch
  interactions — value\_items reverse-lookup, scaling and integer
  narrowing.
- Watchdog-driven Modbus reconnect; exponential-backoff MQTT
  reconnect with subscription replay.
- [mqtt-smarthome 2.0](https://github.com/mqtt-smarthome/mqtt-smarthome/blob/master/SPEC.md)
  topics: `<name>/status/…` as `{"val","ts","lc"}` objects, `<name>/set/…`,
  `<name>/connected`, `<name>/info` and the maintenance topics.
- Pure Go, no CGo — single static binary, distroless Docker image.

## Quickstart

### Linux (Ubuntu / Raspberry Pi OS)

One-liner that downloads the latest release, verifies its checksum,
installs the binaries under `/opt/go-mtec2mqtt`, creates a dedicated
`mtec` service user, runs an interactive 3-question wizard
(`MODBUS_IP`, `MQTT_SERVER`, `HASS_ENABLE`), and registers a hardened systemd unit:

```bash
curl -sSfL https://raw.githubusercontent.com/SukramJ/go-mtec2mqtt/main/script/install.sh | sudo bash
```

Pin a specific version:

```bash
curl -sSfL https://raw.githubusercontent.com/SukramJ/go-mtec2mqtt/main/script/install.sh | sudo bash -s -- 1.8.0
```

The wizard prompts read from `/dev/tty` so they work fine over the
`curl | bash` pipe. Existing `/etc/go-mtec2mqtt/config.yaml` is never
touched. Supports
`linux/amd64` and `linux/arm64` (Raspberry Pi).

After install:

```bash
sudo systemctl status go-mtec2mqtt        # check it stayed up
journalctl -u go-mtec2mqtt -f             # follow the logs
sudo nano /etc/go-mtec2mqtt/config.yaml   # edit MQTT credentials, refresh intervals, …
sudo systemctl restart go-mtec2mqtt       # after editing
```

The unit starts the daemon again after every exit (`Restart=always`) and says
so with `MTEC_SUPERVISED=1`, so that the MQTT restart command works; for a unit
of your own see [Maintenance topics](#maintenance-topics).

To update, run the same command again. The new version is laid out beside the
running one and put in place at the end; when it does not start, the installer
puts the version before it back. That version stays in
`/opt/go-mtec2mqtt.bak.<time>`; older ones are removed.

The new version uses its own `registers.yaml`. If you changed yours in
`/opt/go-mtec2mqtt`, the installer keeps it for good as
`/etc/go-mtec2mqtt/registers.kept.<time>.yaml` and says so: carry your changes
over to the new file.

To go back to an older release, name it: `… | sudo bash -s -- 4.8.0`. Keep a
copy of `config.yaml` from before the update for that: an older release refuses
or ignores options it does not know.

### Docker

```bash
docker run -d --restart unless-stopped \
  --name mtec2mqtt \
  -v /path/to/your/config:/config:ro \
  -v mtec2mqtt-data:/data -e MTEC_DATA_DIR=/data \
  ghcr.io/sukramj/go-mtec2mqtt:latest
```

The volume keeps the way back from an evcc battery mode, the last charge and
discharge limits and the diagnostic reports when the container is made anew.

The container expects a `config.yaml` at `/config/mtec2mqtt/config.yaml`
(the XDG path the daemon walks; `/config/aiomtec2mqtt/config.yaml`, the
path up to 2.x, is still found). Start from
[`config-template.yaml`](./config-template.yaml). Alternatively, supply
every setting via `MTEC_*` env vars and mount no file — the daemon falls
back to an environment-only config when no `config.yaml` is found.

### Home Assistant Add-on

Run the daemon as a Home Assistant add-on with a dedicated config UI and a
sidebar panel for the diagnostic dashboard (served via Ingress):

1. **Settings → Apps → Install app → ⋮ → Repositories** (formerly
   *Settings → Add-ons → Add-on Store*) and add
   `https://github.com/SukramJ/go-mtec2mqtt`.
2. Install **go-mtec2mqtt**, set `modbus_ip` (leave `mqtt_server` empty to
   auto-use the HA MQTT broker), and **Start**.

Full details in [`addon/README.md`](./addon/README.md) and the option
reference in [`addon/DOCS.md`](./addon/DOCS.md).

### Binary

```bash
make build
./bin/mtec2mqtt --config ./config.yaml --registers ./registers.yaml
```

The daemon walks the following paths for `config.yaml` when `--config`
is omitted:

1. `./config.yaml`
2. `$XDG_CONFIG_HOME/mtec2mqtt/config.yaml` (or `$APPDATA/...` on
   Windows)
3. `~/.config/mtec2mqtt/config.yaml`

In 2 and 3 the directory of releases up to 2.x, `aiomtec2mqtt`, is still
searched after `mtec2mqtt`.

`registers.yaml` defaults to the directory of the binary, then the
current working directory.

### Interactive register CLI

```bash
./bin/mtec-util
```

A console with a handful of commands; `help` lists them:

| Command | Effect |
| --- | --- |
| `list`, `groups` | the register catalog, whole or one table per group; needs no inverter |
| `read [GROUP\|all]` | current values of a group, or of all |
| `get [REGISTER]` | current value of the register at an address |
| `set [REGISTER VALUE]` | write a register; it shows the old value and asks before it writes |

A command asks for what is left out. It also takes its commands from a pipe:
`echo "read all" | mtec-util > registers.txt`.

## Configuration

Every field is documented in [`config-template.yaml`](./config-template.yaml).
At a minimum you need:

```yaml
MODBUS_IP: 192.168.1.50      # inverter / espressif gateway address
MODBUS_PORT: 502             # firmware ≥ V27.52.4.0
MODBUS_SLAVE: 247            # optional, default 247; the other common value is 252
MODBUS_TIMEOUT: 5

MQTT_SERVER: localhost
MQTT_PORT: 1883
MQTT_TOPIC: mtec             # optional, the instance name; default "mtec"

HASS_ENABLE: true            # optional Home Assistant discovery
```

`MODBUS_SLAVE` is the inverter's Modbus unit id. Left out, it is `247`
(before, an absent key sent unit id 0, the broadcast address behind a
serial gateway, which nothing answers); an explicit `0` is kept.

`MQTT_TOPIC` is the **instance name**, the first level of every topic
(`<name>/status/…`, `<name>/connected`, …). It defaults to `mtec`; a value
you configured keeps working verbatim (every release before 2.0.0
required it, the examples used `MTEC`). **The name is the only thing that
keeps two instances on one broker apart, and nothing checks it:** two
instances of this bridge — one per inverter — need two different names, or
they overwrite each other's `connected` and `info`. Keep it a single topic
level (no `/`): a multi-level name still works, but runs outside
mqtt-smarthome §3 and is invisible to a tool scanning `+/info`, which the
daemon logs once at start (`mtec2mqtt.mqtt_topic_multi_level`).

To connect over TLS instead of plain TCP, set `MQTT_TLS: true` (the
daemon then dials `tls://` and defaults to port 8883 unless
`MQTT_PORT` is set explicitly). The broker certificate is verified
against the system roots; for a broker whose certificate your own CA
issued, point `MQTT_TLS_CA` at that CA's PEM file. An unusable CA file
stops the daemon at start-up with the file named.
`MQTT_TLS_INSECURE: true` disables broker certificate verification —
only for a broker you control, and only when a CA file is not an
option; never enable it against an untrusted broker. `MQTT_TLS_CA` and
`MQTT_TLS_INSECURE` are mutually exclusive. `MQTT_TLS_CA` /
`MQTT_TLS_INSECURE` without `MQTT_TLS` have no effect and are warned
about.

`MQTT_SSL` / `MQTT_SSL_INSECURE` (releases up to 3.2.0) were renamed to
`MQTT_TLS` / `MQTT_TLS_INSECURE`. A configuration that still sets an old
key — in the file or as `MTEC_MQTT_SSL*` — is refused at start, because
silently ignoring `MQTT_SSL: true` would fall back to plain TCP.

Set `DEVICE_NAME` to give the inverter a friendly name: it becomes the
Home Assistant device name (instead of the generic "MTEC EnergyButler")
and is slugged into every entity's entity-id seed, so HA seeds fresh
entity ids like `sensor.<device_name>_grid_power` — handy to tell multiple
inverters apart. The seed is the slugified English register name, never
the localised display name,
so entity ids stay language-independent; only the display name follows
`LANGUAGE`. The entity `unique_id` is left unchanged, so
enabling this on an existing install does not orphan established entities
or lose their history; only newly created entities pick up the nicer id.
Leave it empty to keep the previous behaviour. The MQTT topic tree also
stays keyed on the inverter serial regardless.

Running **several daemon instances against one Home Assistant
installation** (one per inverter) additionally needs
`HASS_UNIQUE_ID_INCLUDE_SERIAL: true` on every instance: by default the
HA `unique_id`s are serial-less (`MTEC_grid_power`), and the collision is **total** rather than partial — two
default-configured instances render the same 100 entity identities. Since
1.10.0 they at least publish to two different discovery topics (the
document is keyed on the serial), so neither overwrites or retracts the
other; what still collides is the identities inside them, and Home
Assistant binds each `unique_id` to whichever device declared it first.
The opt-in scopes every `unique_id` by the inverter serial
(`MTEC_<serial>_grid_power`). Beware on an existing single-inverter
install: enabling it changes every `unique_id`, which creates fresh HA
entities and orphans the established ones together with their history —
MQTT discovery has no `unique_id` migration.

Float values are rounded to **three decimals**; a register in
`registers.yaml` can state its own `precision` (decimals, e.g.
`precision: 1`), and the highest value a write may set (`max`, in the
register's unit).

**Removed in 3.0.0:** `MQTT_FLOAT_FORMAT` (replaced by `precision`),
`MODBUS_FRAMER` and `MODBUS_RETRIES` (never read: the bridge speaks Modbus
TCP and does not retry a transaction). A configuration that still sets one
starts normally; the key is ignored and logged once as
`mtec2mqtt.config_key_removed`. Remove it.

### evcc

`EVCC_ENABLE: true` publishes the shared evcc profile — the inverter as
three evcc meters (grid, PV, battery) with evcc's units and signs, under
`<name>/status/<serial>/evcc/<role>/<key>`, plus the battery mode command
(`normal` / `holddischarge` / `charge`). The same MQTT surface as
[go-keba2mqtt](https://github.com/SukramJ/go-keba2mqtt) and
[go-zendure2mqtt](https://github.com/SukramJ/go-zendure2mqtt); the
`evcc.yaml` snippet and the details are in [`docs/evcc.md`](./docs/evcc.md).

### Who may open the web UI

`WEB_ENABLE: true` serves the web UI on `WEB_BIND` (`127.0.0.1:8080`). With
`WEB_USER` and `WEB_PASSWORD` the page asks for them. Without them it
answers when it is opened by IP address, as `localhost` or by the name in
`WEB_BIND`; any other name gets a 403. Set a key when the page is opened by a
name (`http://nas.local:8080`) or through a reverse proxy and has no
credentials: the name goes into `WEB_ALLOWED_HOSTS`. `WEB_TRUSTED_PROXIES` is
for a proxy that signs its users in and passes the browser's `Host` header on.

```yaml
WEB_ALLOWED_HOSTS: [nas.local]
WEB_TRUSTED_PROXIES: ["192.168.1.10"]
WEB_ALLOWED_PEERS: ["192.168.1.0/24"]
```

`WEB_ALLOWED_PEERS` limits who may connect at all, with and without
credentials; a proxy has to be listed there too. The bridge's own computer
always may, because the container's health check asks the page. As environment
variables the lists are separated by commas:
`MTEC_WEB_ALLOWED_HOSTS=nas.local,inverter.local`.

### Maintenance topics

On by default (mqtt-smarthome §7), so tools such as the Smart Home Engine
can manage the daemon over MQTT:

| Topic | Effect |
| --- | --- |
| `<name>/maintenance/set/loglevel` | `error` / `warn` / `info` / `debug` — changes the daemon's log level until the next start |
| `<name>/maintenance/set/restart` | graceful shutdown (`connected` → `0`, exit 0) — **only** when a supervisor restarts the process and not within 30 s of the daemon's start, otherwise refused and logged at `warn` |
| `<name>/maintenance/stats` | retained process statistics (`rss`, `heapUsed`, `heapTotal`, `cpu`, `uptime`, `ts`) every `MQTT_STATS_INTERVAL` seconds |
| `<name>/maintenance/set/report` | any payload: cuts the inverter's device profile report in the background, without the web UI; a request while one runs is dropped |
| `<name>/maintenance/report` | retained head of the newest diagnostic report (`id`, `kind`, `subject`, `model`, `trigger`, `start`, `end`, `outcome`, `code`, `responsibility`, `summary`), published when a report is kept — for a Home Assistant notification |

```yaml
MQTT_MAINTENANCE: true       # false switches all of them off
MQTT_STATS_INTERVAL: 60      # seconds; 0 switches the stats off
```

Whether a supervisor restarts the daemon is detected in Kubernetes and in a
container. systemd is not detected: the unit of `script/install.sh` sets
`MTEC_SUPERVISED=1`, and a unit of your own needs `Restart=always` and
`Environment=MTEC_SUPERVISED=1`, otherwise the restart is refused. Set
`MTEC_SUPERVISED=0` to refuse the restart — a container started **without** a
restart policy is detected as supervised, and a restart there is a stop. The
Home Assistant add-on sets `MTEC_SUPERVISED=0`.

> **Security:** anyone who may publish on the broker can restart the
> daemon or raise its log level. Use broker authentication and per-client
> ACLs (the daemon needs `<name>/#`, the discovery prefix and, to read,
> Home Assistant's birth topic `homeassistant/status`, nothing else); on a broker that cannot be secured, set `MQTT_MAINTENANCE: false`.

Every config key can be overridden at runtime via an `MTEC_<KEY>` env
var — useful in Docker / systemd setups:

```bash
MTEC_MQTT_PASSWORD='change-me' ./bin/mtec2mqtt
```

Bool / int / float values are coerced, lists (`WEB_ALLOWED_HOSTS`, …) are
separated by commas; everything else stays a string.

## MQTT topic layout

Since 2.0.0 the daemon follows
[mqtt-smarthome 2.0](https://github.com/mqtt-smarthome/mqtt-smarthome/blob/master/SPEC.md),
`<name>/<function>/<item…>`, with `<name>` = `MQTT_TOPIC`:

```
<name>/status/<serial>/now_base/<key>      current power, SOC, status …
<name>/status/<serial>/now_grid/<key>      per-phase grid voltage / current
<name>/status/<serial>/now_inverter/<key>  per-phase inverter power
<name>/status/<serial>/now_backup/<key>    backup-power readings
<name>/status/<serial>/now_battery/<key>   battery cell readings
<name>/status/<serial>/now_pv/<key>        PV string voltages / currents
<name>/status/<serial>/day/<key>           daily energy totals
<name>/status/<serial>/total/<key>         lifetime energy totals
<name>/status/<serial>/config/<key>        writable settings (mirror)
<name>/status/<serial>/static/<key>        serial / firmware / equipment
<name>/status/<serial>/online              the inverter reachable: true | false
<name>/set/<serial>/<group>/<key>          command topic for writables
<name>/connected = 0 | 1 | 2               daemon / inverter availability (retained)
<name>/info                                instance description (retained JSON)
<name>/maintenance/…                       see "Maintenance topics"
<hass_base>/device/<node-id>/config        ONE retained HA discovery document
```

Old and new, side by side (`MTEC` as the configured name):

| Up to 1.11 | Since 2.0.0 |
| --- | --- |
| `MTEC/<serial>/now-base/grid_power/state` = `-500` | `MTEC/status/<serial>/now_base/grid_power` = `{"val":-500,"ts":…,"lc":…}` |
| `MTEC/<serial>/now-base/consumption/state` = `3500.000` | `MTEC/status/<serial>/now_base/consumption` = `{"val":3500,…}` |
| `MTEC/<serial>/now-base/inverter_status/state` = `Netzbetrieb` (`LANGUAGE: de`) | `MTEC/status/<serial>/now_base/inverter_status` = `{"val":"on-grid",…}` |
| `MTEC/<serial>/config/grid_inject_switch/state` = `1` | `MTEC/status/<serial>/config/grid_inject_switch` = `{"val":true,…}` |
| `MTEC/<serial>/config/charge_limit/set` | `MTEC/set/<serial>/config/charge_limit` |
| `MTEC/bridge/status` = `online` / `offline` | `MTEC/connected` = `2` / `1` / `0` |
| — | `MTEC/status/<serial>/online`, `MTEC/info`, `MTEC/maintenance/…` |

The groups are snake_case (`now-base` → `now_base`, likewise `now_grid`,
`now_inverter`, `now_backup`, `now_battery`, `now_pv`); a
`registers.yaml` of your own that still says `now-base` needs the new
spelling: since 3.0.0 the daemon refuses to start on the old one and names
the rename.

`<serial>` above is the inverter serial **as the inverter reports it**.
`<node-id>` is not: it is that serial put through go-hamqtt's `topic.Slug`
— lower-cased, with every character outside `a-z`, `0-9` and `-` folded to
`_`. For an ordinary alphanumeric serial such as `MT1234567890` that is
just the lower-cased form, `mt1234567890`; a serial containing a space,
`.` or `_` differs further. **Do not compute it: the daemon logs the exact
topic at start-up**, as
`coordinator.discovery_bundle_built topic=<hass_base>/device/<node-id>/config`.

`<hass_base>` is `HASS_BASE_TOPIC`, `homeassistant` unless you changed it;
a trailing slash is trimmed. Home Assistant's birth message is heard on
`homeassistant/status` whatever `HASS_BASE_TOPIC` says: Home Assistant
announces itself there by default even under another discovery prefix.
Set `HASS_BIRTH_TOPIC` only if you changed the birth topic in the MQTT
integration's options.

### Status payloads

Every status item is a JSON object: `val` is the value, `ts` the time of
the reading that produced it and `lc` the time the value last changed,
both in milliseconds since the epoch.

- Numbers are JSON numbers, rounded to the register's `precision` (three
  decimals by default).
- Switches are JSON booleans (`true` / `false`), not `1` / `0`.
- Enumerations carry their stable **English token** (`"on-grid"`,
  `"General mode"`; fault registers `"OK"` or the comma-joined English
  fault names), whatever `LANGUAGE` says. Home Assistant still shows the
  labels of your language: the discovery document maps token to label and
  back.
- A code `registers.yaml` does not map, and a fault register whose only
  set bits it does not name, carry `"Unknown"`; Home Assistant shows the
  entity as unknown, and the daemon logs `coordinator.unmapped_value` with
  the raw value once per register and value.

Status items are **retained** and published **on change and on every
broker reconnect** only — a value identical to the one the broker already
holds is not published again, whatever its timestamp. Read the retained
value rather than counting messages. Status is published at **QoS 0**,
the command subscription is **QoS 1**.

### `set`

Publish to `<name>/set/<serial>/<group>/<key>` — not retained. A plain
value and `{"val": …}` are both accepted; an empty payload and a retained
message are ignored. Switches take `true`/`false`, `1`/`0`, `on`/`off`,
`yes`/`no` in any case; enumerations take the token in any case, a label
in English or German, or the numeric register code; numbers are plain
decimals, a percentage from 0 to 100. A code or value the register does not
have is refused. A request the daemon refuses, or a
write the inverter rejects, is logged at `warn` with its topic and
payload. Nothing echoes the request: the new value appears on the status
topic with the next poll.

While the inverter is away a request waits for the connection for a few
seconds and is then dropped with a log line. One that has waited for more than
two minutes is not carried out any more. evcc's `normal` is the exception: it
is made up for ([`docs/evcc.md`](./docs/evcc.md)).

*Charge active* and *Discharge active* switch the limit between 0 and the last
one above 0. That one is kept in the data directory per serial number, so it
outlives a restart; `CHARGE_ACTIVE_VALUE` and `DISCHARGE_ACTIVE_VALUE` count
only until the daemon has seen one.

### Availability

`<name>/connected` is `0` while the daemon is not running (broker-side
last will, and on a clean shutdown), `1` while it is connected to the
broker but the inverter does not answer over Modbus, and `2` while it does.
An open connection alone does not count: the inverter's gateway can accept one
while the inverter behind it is silent. The inverter's own reachability is also the status item
`<name>/status/<serial>/online`. Every Home Assistant entity requires both
— `connected` ≥ 2 **and** `online` true (`availability_mode: all`) — so
the entities grey out when the daemon goes away *or* the inverter stops
answering, instead of showing stale readings.

Topics and the Home Assistant device are keyed on the serial number. When
another inverter answers at `MODBUS_IP`, the daemon ends with an error and, once
started again, serves it as a device of its own. The one before gets `online`
false; its entities and their history stay until you delete the device.

At a start the daemon clears the `evcc` topics while `EVCC_ENABLE` is off. Two
things it leaves, for you to clear on the broker (an empty retained message):
the topics under a former `MQTT_TOPIC`, and the discovery document
`<hass_base>/device/<node-id>/config` after `HASS_ENABLE` was switched off.

`<name>/info` is published on every broker connect: `name`
(`go-mtec2mqtt`), `version`, `spec` (`2.0`), `go`, `host`, `pid`,
`started`, `maintenance`, plus `modbus` (the inverter's address) and
`ha_discovery`.

### Upgrading to 3.0.0

3.0.0 removes the code that carried installations across the 1.10
(device document) and 2.0 (topic layout) transitions:

- **Coming from 2.x:** nothing to do. Remove `MQTT_FLOAT_FORMAT`,
  `MODBUS_FRAMER` and `MODBUS_RETRIES` from the configuration (they are
  ignored and logged), and rename a hyphenated group (`now-base` …) in a
  customised `registers.yaml` to its snake_case spelling (`now_base`) —
  the daemon refuses to start on one and names the rename.
- **Coming from a release before 2.0:** run **2.2.0** once first. It clears
  the retained topics of the old layout and the per-entity discovery
  configs; 3.0.0 no longer does, and Home Assistant refuses the device
  document while a per-entity config for one of its entities is still
  retained.

2.0.0 moved every topic to mqtt-smarthome 2.0; anything that reads raw
topics (Node-RED, Telegraf, `mosquitto_sub`, evcc) reads `<name>/status/…`
and parses the JSON `val`.

### Home Assistant discovery: one document per device

Discovery is published as a **single retained device document** at
`<hass_base>/device/<node-id>/config`, carrying the `device` block once,
an `origin` block, and all 100 entities as components. Home Assistant
**2024.11 or newer** is required.

**Nothing is re-keyed** across releases: every `unique_id` is what it has
always been, and `unique_id` is what Home Assistant's entity registry is
keyed on, so history, renames, icons, areas and automation references
survive upgrades. `MQTT_TOPIC` namespaces nothing in a `unique_id`, but it
keys every state topic: changing it later moves the entities to the new
topics and leaves the old ones retained.

> **Two daemons against two inverters** own two different documents,
> because the topic is keyed on the serial. The entity `unique_id`s are
> still shared by default, though, and Home Assistant binds each one to
> whichever device declared it first. Set
> `HASS_UNIQUE_ID_INCLUDE_SERIAL: true` on **both** instances if you run
> more than one. (It is a deliberate one-way change: it rewrites every
> `unique_id` and orphans the existing entities.)

> **A register removed from `registers.yaml`** leaves its entity behind in
> Home Assistant: a document that no longer names a component does not
> remove it. Delete the entity in Home Assistant.

## Diagnostic reports

Every start, every run of failed polls or reconnects, and every refused or
failed write leaves a **diagnostic report**: the steps with their typed
errors (the Modbus exception, the broker's reason code), the Modbus
requests of the operation at header level (function, unit id, register
range, result — never a value written), and the debug log of exactly that
operation, whatever `DEBUG` is set to. A failed write is read back once,
so the report says what the inverter holds afterwards. A fixed table of
codes reads it into a diagnosis with who acts and what to try. The web UI
lists the reports under **Diagnostics**; "Open issue" opens the bug form
prefilled and copies the report for pasting. No variant carries a
password — they are masked on the console log too; the public one also
hashes `MODBUS_IP`, the inverter's serial number, the broker, the accounts,
the names you gave the device and the instance, and the computer's name and
home directory.

When the inverter accepts the connection but does not answer the first
read under `MODBUS_SLAVE`, the bridge runs a **unit-id probe** once: with
its own connection closed, it reads the serial-number register under
`MODBUS_SLAVE`, 247, 252, 255 and 1, one short connection at a time, and
names the unit id that answers (`modbus-unit-mismatch`).

For an inverter with missing or wrong values, **Create device profile**
lists every register of `registers.yaml` with its last value and what the
bridge makes of it (curated: a Home Assistant entity, or MQTT only by
design; skipped: not polled; unknown: a value its labels do not cover). A **learn
recording** captures every value that changes at the polls while you act
in the M-TEC app, with your notes. Both only read what the polls read and
go into the *Device support* issue form.

The newest 20 reports per kind are kept in `$MTEC_DATA_DIR/diagreports`
(the add-on: `/data/diagreports`; the service of the Linux installer:
`/var/lib/go-mtec2mqtt/mtec2mqtt/diagreports`), else
`$XDG_STATE_HOME/mtec2mqtt/diagreports` or
`~/.local/state/mtec2mqtt/diagreports`; without a writable directory
they stay in memory. In a container, mount a volume and set
`MTEC_DATA_DIR`. The data directory also keeps the evcc battery mode across a
restart ([`docs/evcc.md`](./docs/evcc.md)), and the inverter's serial number with
its last charge and discharge limit (`inverter-<name>.json`). A file that cannot
be read is set aside as `.unreadable` and named in the log.

| Code | Who acts | Meaning |
| --- | --- | --- |
| `modbus-unreachable` | network | no TCP connection to `MODBUS_IP:MODBUS_PORT`, or it was lost |
| `modbus-timeout` | inverter | the connection stands, but no answer within `MODBUS_TIMEOUT` |
| `modbus-unit-mismatch` | you | the inverter answers under another unit id than `MODBUS_SLAVE` |
| `modbus-tid-mismatch` | network | a stale answer, typically of a second Modbus client |
| `modbus-connection-closed` | inverter | the inverter closed the connection during a request |
| `modbus-exception-illegal-address` | bridge | a register of the catalogue does not exist on this firmware |
| `modbus-exception` | inverter | another Modbus exception |
| `inverter-identity-missing` | inverter | the STATIC read gave no usable serial number |
| `register-catalog-missing`, `register-catalog-invalid` | you | `registers.yaml` not found, or it does not load |
| `value-unmapped` | bridge | a value the catalogue has no label for |
| `command-target-unknown`, `command-value-invalid` | you | a command names no writable register, or a value it does not take |
| `write-refused` | inverter | the inverter answered the write with an exception |
| `command-queue-full` | you | too many commands at once |
| `config-invalid`, `command-unroutable`, `mqtt-*`, `internal` | — | shared by all bridges (go-bridgeui) |

## Development

```bash
make build           # compile both binaries into bin/
make test            # full test suite with race detector
make check           # vet + gofumpt + lint + test, the local gate
make docker          # build the container image
```

The codebase is laid out around the natural seams of the data flow:

```
cmd/mtec2mqtt/       daemon entry point
cmd/mtec-util/       interactive register CLI
internal/config/     YAML loader + MTEC_* env overlay + validation
internal/registers/  catalog loader, type-aware decoders, address clustering
internal/modbus/     catalog-aware Reader over sukramj.dev/go-modbus
internal/hass/       Home Assistant discovery payload builder
internal/evcc/       the shared evcc profile
internal/coordinator/ orchestration: poll loops, pseudo-registers, write queue
internal/diag/       diagnostic reports: codes, unit-id probe, Modbus traffic
internal/state/      live values shared between the coordinator and the web UI
internal/web/        adapter to the go-bridgeui dashboard, layout and labels
internal/version/    build-info package
```

The MQTT transport is no longer part of this tree: it is the external
[`sukramj.dev/go-mqtt`](https://github.com/SukramJ/go-mqtt) module
(MIT-licensed, `openccu-loom` provenance — see [Credit](#credit)), pulled in
as a regular `go.mod` dependency.

The Modbus-TCP transport is the shared
[`sukramj.dev/go-modbus`](https://github.com/SukramJ/go-modbus) module
(MIT, also used by go-keba2mqtt). Its MBAP codec is tested against golden
frames that are cross-checked byte for byte with `pymodbus`.

[`docs/provenance.md`](./docs/provenance.md) says where the facts about the
inverter and the files of this repository come from.

Parts of go-mtec2mqtt are developed with agentic AI assistance, primarily
[Claude Code](https://www.anthropic.com/claude-code). Submitted issues are
also triaged and analysed with agentic help. Every change is still
reviewed by a human maintainer and has to pass the project's test suite
before it lands — the AI accelerates the work, it does not replace the
review gate. The same rules apply to contributions: AI-assisted work is
welcome under the [AI contribution policy](./AI_POLICY.md).

## Compatibility

| Component  | Status                                                          |
|------------|-----------------------------------------------------------------|
| Inverter   | M-TEC Energybutler GEN3. Potentially Wattsonic / Sunways / Daxtromn. |
| Firmware   | V27.52.4.0 and newer (Modbus TCP on port **502**). Older firmware speaks Modbus RTU framing on port 5743, which this bridge does not. |
| MQTT       | MQTT 5.0, plain TCP (port 1883) or TLS (port 8883, `MQTT_TLS: true`, optional private CA via `MQTT_TLS_CA`). |
| Go         | 1.27+                                                           |

## Credit

- Original Python project:
  [SukramJ/aiomtec2mqtt](https://github.com/sukramj/aiomtec2mqtt)
  (LGPL-3.0).
- Upstream Python ancestor:
  [croedel/MTECmqtt](https://github.com/croedel/MTECmqtt) by **Christian
  Rödel** (LGPL-3.0) — the original reverse-engineering work this project
  builds on, including the register catalogue. Thank you!
- Pure-Go MQTT stack: [SukramJ/go-mqtt](https://github.com/SukramJ/go-mqtt)
  (MIT-licensed), a standalone module extracted from
  [SukramJ/openccu-loom](https://github.com/SukramJ/openccu-loom) and pulled
  in as a `go.mod` dependency; its MIT copyright notice lives in that
  module, not in this repo.

## License

This repository distributes **two separately authored works**, under
different licences:

| Part | Licence | |
| --- | --- | --- |
| **The program** — `cmd/`, `internal/`, the rest of the source tree | **MIT** | [LICENSE](./LICENSE) |
| **The register catalogue** — `registers.yaml` | **LGPL-3.0-or-later** | [LICENSE.registers](./LICENSE.registers) |

The catalogue — the Modbus register selection, ordering and
display names — derives from Christian Rödel's
[`croedel/MTECmqtt`](https://github.com/croedel/MTECmqtt) and carries his
copyright.

The program reads the catalogue from the filesystem at run time; it is not
compiled into the binary, so the two remain separable.

[`NOTICE.md`](./NOTICE.md) records where the catalogue comes from, compared
entry by entry.
