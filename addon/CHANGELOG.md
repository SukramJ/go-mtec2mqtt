# Version 4.9.0 (2027-01-01)

## Changed

- **The web page starts first**, before the broker and the inverter. Without the
  broker it shows the inverter's values and says that the broker is missing; the
  container's health check stays green then. A taken web port no longer ends the
  bridge: it logs the error and tries again.
- **`connected` is 2 and `online` is `true` only while the inverter answers.** An
  open connection counted, so an inverter that hangs looked available.
- **Another inverter at the same address ends the bridge with an error**, and the
  next start serves it as its own device. It was published and commanded under
  the serial number of the old one.
- **The last charge and discharge limit outlive a restart.** "Charge active" and
  "Discharge active" went back to `CHARGE_ACTIVE_VALUE` and
  `DISCHARGE_ACTIVE_VALUE` when the bridge had started while the limit was 0.
- **A command older than two minutes is dropped**, with a log line and a report.
  One could be carried out long after an outage. evcc's `normal` is exempt.
- At a start the retained `evcc` topics are cleared while `EVCC_ENABLE` is off.
- The installer lays the new version out beside the running one and puts the old
  one back when the new one does not start. It keeps the newest backup only, and
  a `registers.yaml` you changed for good, in `/etc/go-mtec2mqtt`.
- While the inverter or the broker is away the log holds one line for it, not one
  per try and value.
- Library updates: go-bridgeui v0.13.0, go-hamqtt v0.47.0,
  go-mqtt v1.10.1, go-ha-catalog v0.6.3, go-modbus v0.4.2.

## Fixed

- After a reconnect every value is read at once, and a value from before it is no
  longer published as new.
- Home Assistant's birth message sends the discovery document again. It was left
  out as unchanged, so a document somebody had cleared stayed away.
- Values are polled and commands taken while the bridge waits for Home Assistant
  (`HASS_BIRTH_GRACETIME`), and when the broker refuses a subscription.
- An evcc battery mode that arrives before the inverter was first read is carried
  out once it was.
- `connected` 0 is sent at a stop also right after a fault of the broker.
- A diagnostic report in work when the bridge stops is kept.
- **The add-on waits for Home Assistant's MQTT service** when `mqtt_server` is
  empty and the service is not there yet, as after a power cut. It used to go on
  with `core-mosquitto` and no login until somebody restarted it.

## Documentation

- The Docker command restarts the container after a power cut
  (`--restart unless-stopped`) and keeps its data in a volume. With the one
  before, `--rm`, the container was gone after a crash or the MQTT restart
  command. **Create your container anew if you used it.** The image now has a
  `/data` the bridge may write to, so a new volume works there.

# Version 4.8.0 (2026-12-30)

## Changed

- **Charge and discharge limit take at most 200 A.** A higher value is refused.
  The "Charge active" and "Discharge active" switches write at most 200 A, also
  when `CHARGE_ACTIVE_VALUE` or `DISCHARGE_ACTIVE_VALUE` is higher. 200 A is our
  choice, not the manufacturer's: it is the factory default seen on two inverters
  of one model, and we found no document with a maximum. An automation that sets
  the limit to 0 and later restores a value above 200 A must restore 200, else
  the limit stays 0. It is `max` of the two registers in
  `registers.yaml`; a file of your own without it stays without the limit.

# Version 4.7.0 (2026-12-30)

## Fixed

- **evcc battery mode: `normal` finds the way back** ([docs/evcc.md](https://github.com/SukramJ/go-mtec2mqtt/blob/main/docs/evcc.md)).
  The operation mode to restore, the wanted mode and the time of the last
  command are stored in the data directory before the inverter is written.
  `normal` restores the right mode after a restart, after a write whose answer
  was lost, and when it arrives while `charge` or `holddischarge` is still
  being carried out. A `normal` that fails is tried again after a reconnect
  and at most a minute apart, also with `EVCC_BATTERYMODE_TIMEOUT: 0`, and
  that timeout goes on across a restart.
- **evcc battery mode: your own choice stays.** If you change the inverter's
  operation mode during a hold or charge, `normal` no longer overwrites it.

## Changed

- `evcc/battery/batterymode` can be `unknown`: after a start without a stored
  state while the inverter is in Economic or UPS mode or its operation mode
  cannot be read, and while a hold, a charge or the way back to normal was
  sent but not confirmed. A mode sent again meanwhile is carried out. It was
  `normal` before.
- The web UI's write interface refuses a battery mode with `EVCC_ENABLE` off,
  and until the inverter has been read at the start.
- With `EVCC_ENABLE` switched off during a hold or charge, the next start
  returns the battery to normal.
- **Commands keep to the register catalogue.** `<name>/set/…`, the web UI and
  `mtec-util` refuse a code that `registers.yaml` does not list for the
  register (`mode`), anything but on and off for a switch, a percentage outside
  0 to 100, and a number that is not a plain decimal (`1e3`). Such a value was
  written to the inverter before. If you use your own
  `registers.yaml`: a writable register with `hass_value_items` accepts the
  codes listed there and no other. `charge_limit` and `discharge_limit` have no
  known upper limit and accept 0 to 6553.5 A as before.
- **Update while evcc holds no battery mode**: the versions before this one did
  not store the operation mode to go back to.
- Containers: mount a volume and set `MTEC_DATA_DIR`, otherwise the battery
  mode is forgotten when the container is replaced.

# Version 4.6.0 (2026-12-30)

## Added

- **Who may open the web UI**: `WEB_ALLOWED_HOSTS`, `WEB_TRUSTED_PROXIES` and
  `WEB_ALLOWED_PEERS` (also as `MTEC_…`, separated by commas) name the hosts
  the page is opened by, the proxies that sign their users in and the
  addresses that may connect.
- **Add-on options `web_user` and `web_password`**: the web UI asks for them,
  in the Home Assistant panel too.

## Changed

- **Opening the web UI by a name needs a setting.** Without `WEB_USER` and
  `WEB_PASSWORD` the page answers when it is opened by IP address, as
  `localhost` or by the name in `WEB_BIND`. If you open it by another name or
  through a reverse proxy, add that name to `WEB_ALLOWED_HOSTS` or set a user
  and a password.
- **Add-on: a mapped port needs a password.** Without `web_password` the web UI
  is served through the Home Assistant panel only. To open it by a port
  assigned under *Network*, set `web_user` and `web_password`.
- **systemd: the MQTT restart command needs `MTEC_SUPERVISED=1`.** The service
  of `script/install.sh` now has it, with `Restart=always`. **Run the installer
  again** to get the new unit; it leaves `config.yaml` alone. A unit of your
  own needs both lines, otherwise `<name>/maintenance/set/restart` is refused.
  Containers and Kubernetes are detected as before.
- The public variant of a diagnostic report also hashes the name of the
  instance, the computer's name and home directory, and what a refused
  configuration names. Names any installation may have, such as `mqtt` or
  `localhost`, stay readable.
- Library updates: go-bridgeui v0.11.0 (long log texts in a report are cut, at
  most 64 pages follow the live values at the same time, an open page
  reconnects by itself after a restart), go-hamqtt v0.46.0, go-mqtt v1.10.0.

# Version 4.5.0 (2026-12-24)

## Fixed

- **Configuration keys in lower or mixed case are honoured**: a key such
  as `refresh_now: 30` in `config.yaml`, or an override such as
  `MTEC_refresh_day=120`, was silently dropped (yaml.v3 matches keys to
  their names exactly). The setting fell back to its default, or, where
  the key still counted as set, stayed at 0, which the start then
  refused with a misleading "got 0" error. Keys are now matched
  regardless of case; a key given twice in different case is refused
  with an error naming it.
- **evcc snippet works with current evcc** (tested against 0.321):
  `docs/evcc.md` now declares `batterymodes: ["normal", "holddischarge",
  "charge"]` on the battery meter. evcc 0.316 and later cannot ask an MQTT
  setter which modes it supports and refused the snippet's `batterymode`
  with "battery mode: no supported modes, add batteryModes". A docs test
  keeps the list equal to the modes the bridge accepts.
- **Installer without a terminal**: the answer to a question also held the
  question, so `config.yaml` got a wrong `MODBUS_IP` and
  `MQTT_SERVER`.
- **Quotes and backslashes in the installer's answers**: a `"` or `\` could
  make `config.yaml` unreadable, and the service did not start. Answers are
  now written as they were typed.
- **Diagnostic reports of the installed service survive a restart**: the
  service of `script/install.sh` had no directory it may write to, and its
  reports were lost with every restart. They are now in
  `/var/lib/go-mtec2mqtt`. **For an existing installation run the installer
  again**; it rewrites the systemd unit and leaves `config.yaml` alone.

## Changed

- **evcc battery mode `holddischarge`**: `battery/batterymode` publishes
  `holddischarge` instead of `hold`, evcc's name since 0.320. The command
  still accepts `hold` (and `1`/`2`/`3`).
- **Heads and notices**: the heads of the files name "The go-mtec2mqtt
  Authors" (`AUTHORS`); `NOTICE.md` lists what comes from another work,
  `docs/provenance.md` has the rules and `script/headercheck` checks them.
  The release archives and the Docker and add-on images carry `NOTICE.md`
  and `LICENSE.registers` beside `registers.yaml`.
- **Text of the GPL version 3**: `LICENSE.registers.GPL-3.0` holds the text
  `LICENSE.registers` refers to and is shipped beside it.
- **`mtec-util` is a console with commands**: `list`, `groups`, `read`, `get`
  and `set` take their argument on the same line (`read all`,
  `set 52601 30`) and ask for it when it is left out. The numbers `1` to `5`
  and `x` still select the same functions, so a script that pipes them in
  goes on; its output looks different (aligned columns instead of
  semicolons). `set` shows the old value beside the new one before it asks,
  and the register's value after the write.
- **`config-template.yaml`** is regrouped and its comments are rewritten.
  Keys and values are the same; an existing `config.yaml` needs no change.
- **Comments and pages**: statements about the inverter, Home Assistant and
  this bridge checked against the code and corrected, among them the add-on
  page's upgrade notes: coming from a release before 2.0, run 2.2.0 once
  first.
- Library updates: go-bridgeui v0.7.1: a diagnostic report that could not be
  written to disk opens all the same, and the page gives the right advice for a
  command the bridge cannot route and for a finished recording;
  go-hamqtt v0.45.1, go-ha-catalog v0.6.2, go-mqtt v1.9.2, go-modbus v0.4.1.

## Added

- **evcc `battery/minsoc`**: the on-grid battery end SOC (register 52503,
  `on_grid_soc_limit`) as the battery meter's `minsoc`, as in evcc's own
  `solinteg-gen3` template. The snippet also shows `capacity`, which evcc
  needs to plan with the battery and the inverter has no register for.

# Version 4.4.0 (2026-12-20)

## Added

- **"Open issue" prefills more** (go-bridgeui v0.7.0): besides the title
  and the report, the issue form gets the bridge's version, the
  installation (bug report) and the model (device support).
- **Reports over MQTT** (go-hamqtt v0.45.0, go-bridgeui v0.6.0):
  `<name>/maintenance/set/report` (any payload) cuts the inverter's device
  profile without the web UI, and `<name>/maintenance/report` carries the
  retained head of the newest report (code, who acts, summary) for a Home
  Assistant notification. Both follow `MQTT_MAINTENANCE`.
- **Diagnostic reports** (go-bridgeui `diagreport`). Every start (config,
  `registers.yaml`, broker, Modbus connect, STATIC read), every run of
  failed polls of a register group or of failed reconnects, and every
  refused or failed write leaves a report: steps with typed errors (the
  Modbus exception, the broker's reason code), the Modbus requests at
  header level through go-modbus's new observer (function, unit id,
  register range, result, duration — never a register value), the
  register read back after a failed write, and the debug log of exactly
  that operation, whatever `DEBUG` says. A diagnosis reads it into a
  stable code with who acts and what to try (15 M-TEC codes, e.g.
  `modbus-unit-mismatch`, `modbus-timeout`,
  `modbus-exception-illegal-address`, `register-catalog-missing`,
  `write-refused`; README *Diagnostic reports*). The web UI's new
  **Diagnostics** section lists them, downloads both variants and opens
  the issue form prefilled. The passwords are in no variant — and are now
  masked on the console log too; the public variant hashes `MODBUS_IP`,
  the broker and the inverter's serial number. Kept: the newest 20 per
  kind in `$MTEC_DATA_DIR/diagreports` (add-on `/data/diagreports`), else
  the XDG state directory.
- **Unit-id probe** (#68): when the first STATIC read times out or the
  answer carries another unit id, the bridge closes its connection and
  reads the serial-number register once under `MODBUS_SLAVE`, 247, 252,
  255 and 1, one short connection at a time; the report names the unit
  id that answers.
- **Device profile and learn recording** for the inverter: every register
  of `registers.yaml` with its last value and what the bridge makes of it
  (MQTT-only registers count as curated; values the catalogue has no label for are listed as unknown; the first
  one cuts a profile on its own, code `value-unmapped`), and a recording of
  every value that changes at the polls while you act, with your notes.
  New issue form *Device support* (`device_support.yml`, also in German).
- Bug report form: a *Diagnostic report* field; with the pasted report the
  debug log and the register values are not needed (AI_POLICY.md updated).

## Fixed

- A STATIC read at start that timed out left the Modbus connection closed,
  and every further attempt failed with "not connected" until a restart:
  the watchdog that reconnects starts only after the STATIC read. The
  start now reconnects before the next attempt.

## Changed

- Dependency: `github.com/SukramJ/go-bridgeui` 0.7.0 (was 0.4.1).
- Dependency: `sukramj.dev/go-hamqtt` 0.45.0 (was 0.44.0).
- Dependency: `sukramj.dev/go-modbus` 0.4.0 (was 0.3.1).
- The coordinator's and the Modbus client's log records carry
  `subject=inverter`.
- Issue guard pinned to `SukramJ/.github` v1.1.0, which accepts the
  diagnostic report instead of the two files.

# Version 4.3.0 (2026-12-13)

## What's Changed

### Changed
- Dependency: `sukramj.dev/go-hamqtt` 0.44.0 (was 0.42.0; Home Assistant 2026.12.2).
- Dependency: `sukramj.dev/go-ha-catalog` 0.6.1 (was 0.5.0; Home Assistant 2026.12.2).
- Dependency: `sukramj.dev/go-mqtt` 1.9.1 (was 1.9.0).
- Dependency: `sukramj.dev/go-modbus` 0.3.1 (was 0.3.0).
- Dependency: `github.com/SukramJ/go-bridgeui` 0.4.1 (was 0.4.0).
- **The 32-bit (armv7) add-on, image and release targets are dropped.**
- Built with Go 1.27.5.

# Version 4.2.0 (2026-12-02)

## What's Changed

### Changed
- Dependency: `sukramj.dev/go-mqtt` 1.9.0 (was 1.8.0).
- Dependency: `sukramj.dev/go-hamqtt` 0.42.0 (was 0.41.0).
- Dependency: `sukramj.dev/go-ha-catalog` 0.5.0 (was 0.4.0).
- Dependency: `sukramj.dev/go-modbus` 0.3.0 (was 0.2.0).
- **`MODBUS_SLAVE` defaults to `247`** when the key is absent. Before, an
  absent key sent unit id 0, the broadcast address behind a
  Modbus-TCP-to-serial gateway, which no device answers. An explicit
  value, `0` included, is kept. A config without `MODBUS_SLAVE` used to
  send unit 0; if your inverter's unit id is not 247, set it explicitly.
  The add-on is unaffected: it always passes its `modbus_slave` option.
- **Home Assistant's birth is heard on `homeassistant/status` whatever
  `HASS_BASE_TOPIC` is.** Home Assistant announces itself there by
  default also under another discovery prefix; with a non-default
  `HASS_BASE_TOPIC` the daemon listened on `<HASS_BASE_TOPIC>/status` and
  never heard that birth. The add-on (fixed `homeassistant`) is
  unaffected. If you had moved Home Assistant's birth topic to
  `<HASS_BASE_TOPIC>/status` to match, set `HASS_BIRTH_TOPIC` to that
  topic.
- `<name>/maintenance/set/restart` is refused within 30 seconds of the
  daemon's start (logged as `publisher.maintenance.restart_refused`), so
  a repeated command cannot restart a supervised daemon in a loop.
- The device document's size check against the broker's maximum packet
  size uses the MQTT client's exact PUBLISH size instead of an estimate.
- A Modbus read cut short by the daemon's own shutdown is no longer
  logged as `coordinator.read_failed`, and the remaining register
  clusters of that group are not tried.
- A publish refused while the broker connection is down no longer counts
  toward opening the MQTT circuit breaker, so the first publishes after
  a reconnect are no longer refused.
- The retained-config check before the device document is published
  subscribes `<HASS_BASE_TOPIC>/+/+/config` and
  `<HASS_BASE_TOPIC>/+/+/+/config` instead of `<HASS_BASE_TOPIC>/#`.
- A `set` command whose value is wrapped and empty or blank
  (`{"val":""}`, `{"val":"  "}`) is now dropped like an empty payload
  (logged at debug as `publisher.command.empty_set`), and a wrapped
  string value loses its leading and trailing spaces, as a plain payload
  already did.
- New option `HASS_BIRTH_TOPIC` (add-on: `hass_birth_topic`): the topic
  Home Assistant announces itself on. Unset means Home Assistant's
  default, `homeassistant/status`; set it only if you changed the birth
  topic in the MQTT integration's options. A value with `+`, `#` or NUL
  is refused at startup.
- On every (re)connect to the broker the MQTT circuit breaker is closed
  again, so publishes a connection drop failed cannot keep refusing the
  first publishes on the new connection.

# Version 4.1.0 (2026-10-27)

## What's Changed

### Changed
- **The web UI follows Home Assistant's look** (go-bridgeui 0.4.0). In the
  add-on panel it takes Home Assistant's live theme — colours, light/dark
  mode and card style, custom themes included — and hides its own toggle.
  Opened directly it uses Home Assistant's default light and dark palettes,
  following the system preference, instead of the former navy theme.
- **Add-on sidebar title** is now `M-TEC` instead of `go-mtec2mqtt`.

# Version 4.0.0 (2026-10-26)

## What's Changed

### Breaking
- **`MQTT_SSL` / `MQTT_SSL_INSECURE` are renamed to `MQTT_TLS` /
  `MQTT_TLS_INSECURE`.** Migration: rename the keys (env
  `MTEC_MQTT_SSL*` → `MTEC_MQTT_TLS*`). A configuration that still sets
  an old key — in the file or the environment, even set to `false` — is
  refused at start with `MQTT_SSL was renamed to MQTT_TLS`, because a
  silently ignored `MQTT_SSL: true` would fall back to plain TCP.

### Added
- **Private CA for the broker: `MQTT_TLS_CA`.** A PEM CA bundle the
  broker certificate is verified against instead of the system roots.
  An unusable file stops the daemon at start with the file named.
  `MQTT_TLS_CA` together with `MQTT_TLS_INSECURE` is a configuration
  error; either one without `MQTT_TLS` has no effect and is warned about.
  `MQTT_TLS_INSECURE` now logs a warning at start.
- **`MQTT_PORT` may be omitted**; it defaults to 1883, or 8883 with
  `MQTT_TLS` — what config-template.yaml already promised.
- **Add-on: TLS options.** `mqtt_tls`, `mqtt_tls_ca` and
  `mqtt_tls_insecure`; `/ssl` and `/share` are mapped read-only for the
  CA file. With `mqtt_server` empty, the auto-detected Home Assistant
  MQTT service switches TLS on when it reports it.
- go-mqtt 1.7.0.

### Changed

- go-bridgeui v0.3.0: the dashboard translates value names and problem
  events through the bridge's labels, and a wide card no longer pushes the
  page past the window.

# Version 3.2.0 (2026-10-26)

## What's Changed

### Changed
- **The web UI comes from go-bridgeui.** The dashboard is now the shared
  [go-bridgeui](https://github.com/SukramJ/go-bridgeui) module (v0.1.0),
  the same one go-keba2mqtt and go-zendure2mqtt embed. It looks and works
  as before. Two things are new: the browser loads the new UI after an
  update (content-hash ETag), and an empty evcc section and its menu entry
  stay hidden.
- **API.** `/api/registers` is replaced by `/api/items` (the writable
  items with their controls); `/api/health`, `/api/status`, `/api/snapshot`
  and `/api/config` now have go-bridgeui's shape, and `/api/ui` is new.
  `POST /api/write` still takes `{"key","value"}`. An unknown key now
  answers 400 instead of 404.
- MQTT and Home Assistant are unchanged.

# Version 3.1.0 (2026-10-26)

## What's Changed

### Added

- **The web UI shows the evcc profile.** With `EVCC_ENABLE` on, a new
  "evcc profile" section lists what the bridge publishes below
  `<name>/status/<serial>/evcc/` (grid, PV and battery power, energy,
  SOC and the battery mode), labelled and with units. The system card
  shows whether the profile is on. Off, the section stays hidden.

# Version 3.0.0 (2026-10-26)

## Upgrade note

**Installations older than 2.0.0 must run 2.2.0 once before upgrading to
3.0.0.** 3.0.0 no longer clears the retained topics of the pre-2.0 layout
or retracts the per-entity discovery configs of releases before 1.10, and
Home Assistant refuses the device document while a per-entity config for
one of its entities is still retained. From any 2.x release the upgrade
needs nothing beyond the configuration clean-up below (#76).

## What's Changed

### Breaking Changes

- **`MQTT_FLOAT_FORMAT`, `MODBUS_FRAMER` and `MODBUS_RETRIES` are removed.**
  A configuration that still sets one starts normally; the key is ignored
  and logged once as `mtec2mqtt.config_key_removed`. Floats are now rounded
  to three decimals, or to the new per-register `precision` field in
  registers.yaml (`precision: 1`). An `MQTT_FLOAT_FORMAT` other than the
  default `.3f` no longer takes effect; set `precision` instead.
- **Hyphenated groups in registers.yaml are refused.** A customised
  catalogue that still spells a group the pre-2.0 way (`now-base`, …) stops
  the daemon at start with the rename to make (`now_base`). 2.x accepted it
  with a warning.
- **The config directory is `mtec2mqtt`.** The daemon looks for
  `$XDG_CONFIG_HOME/mtec2mqtt/config.yaml` (`/config/mtec2mqtt/config.yaml`
  in the container) and `~/.config/mtec2mqtt/config.yaml` first. The old
  `aiomtec2mqtt` directory is still searched after it, so existing
  installations and Docker mounts keep working; it will be dropped in a
  later major release.
- The add-on drops the ignored `modbus_retries` and `modbus_framer`
  options.

### Removed

- The start-up sweep of the pre-2.0 topic layout, the orphan sweep of
  per-entity discovery configs, the explicit four-segment supersede form
  and the clean-up of `<hass_base>/status/lwt` on every connect. Superseded
  configs are still retracted where the broker retains one
  (`SupersedeObserved`), so a forgotten one cannot block the document.
- The frozen pre-2.0 per-entity discovery builder and its goldens. The
  device document (`internal/hass/testdata/bundle_{en,de}.json`) and the
  identity plane (`identity.json`: document topic, node id, device
  identifiers, every component's `unique_id` and `default_entity_id`) stay
  pinned; every identity is unchanged.
- The ADR 0070 measurement notes (`notes/adr0070-*`); they remain in the git
  history.
- Comments and docs that justified behaviour by parity with the Python
  `aiomtec2mqtt`, which is no longer the reference.

### Fixed

- `CLAUDE.md` named LGPL-3.0 as the licence of the code. The program is
  MIT; only `registers.yaml` is LGPL-3.0-or-later (`LICENSE.registers`).

# Version 2.2.0 (2026-10-26)

## What's Changed

### Added

- **evcc profile** (#75). `EVCC_ENABLE: true` (add-on option
  `evcc_enable`) publishes the inverter as three evcc meters under
  `<name>/status/<serial>/evcc/<role>/<key>`, with evcc's units and signs:
  `grid` (power positive while importing, phase powers, imported and
  exported energy), `pv` (power, energy) and `battery` (power positive
  while discharging, state of charge, discharged and charged energy). The
  battery mode command `evcc/battery/batterymode` (`normal`, `hold`,
  `charge`, or evcc's `1`/`2`/`3`) switches the inverter to Economic mode
  (hold) or UPS mode (charge from the grid), as evcc's own template does,
  and `normal` restores the operation mode the inverter had before. An
  unchanged mode writes nothing. `EVCC_BATTERYMODE_TIMEOUT` returns the
  battery to normal when evcc stops re-sending hold or charge. The same MQTT
  surface as go-keba2mqtt and go-zendure2mqtt; `docs/evcc.md` has the
  `evcc.yaml`, and a test keeps its topics in line with what the bridge
  publishes.

### Changed

- **No more retractions on every connect.** The bridge now retracts a
  superseded per-entity discovery config only where the broker still
  retains one (go-hamqtt `SupersedeObserved`). Until now it re-sent 100
  empty retractions on every connect, long after the migration to the
  device document, and Home Assistant logged each as "Received a
  conflicting MQTT discovery message". The first discovery publish of a
  connection now waits for a two-second snapshot of the broker.

### Deprecated

- `MODBUS_FRAMER`, `MODBUS_RETRIES` and `MQTT_FLOAT_FORMAT` are removed in
  3.0.0 and logged as `mtec2mqtt.config_deprecated` when set (#76).
  `MODBUS_FRAMER` and `MODBUS_RETRIES` were never read: the bridge speaks
  Modbus TCP and does not retry a transaction, so firmware older than
  V27.52.4.0 (RTU framing on port 5743) was never supported, whatever the
  docs said. The add-on no longer passes `modbus_framer` / `modbus_retries`
  on and keeps them only as optional, ignored options.
- **3.0.0 removes the migration code of 1.10 and 2.0** (#76): the pre-2.0
  topic sweep, the per-entity discovery retraction and orphan sweep, and the
  `<hass_base>/status/lwt` clean-up. An installation older than 2.0 must run
  2.2.0 once before upgrading to 3.0.0.

# Version 2.1.1 (2026-10-12)

## What's Changed

### Fixed

- **Modbus unit ids above 247 are accepted.** The daemon refused
  `MODBUS_SLAVE` above 247 (the serial slave-id cap, which does not apply
  over Modbus TCP) and the add-on schema stopped at 247 too; both now take
  the full 0–255 range (#68). 247 stays the default; if the gateway does
  not answer on it, 252 is the other common default.

# Version 2.1.0 (2026-10-12)

## What's Changed

### Changed

- **One bad entity no longer withholds the whole device document.** Home
  Assistant refuses a device document whole only over its device and origin
  blocks, shared availability, or a component's platform and unique id; any
  other bad component costs just that entity. The bridge now uses go-hamqtt
  0.37.0 containment: a component Home Assistant would reject is left out
  (and its existing per-entity config is not swept), the rest are published.
  A document with a document-level error, or with nothing left, is still
  refused before anything is retracted.
- Updated go-hamqtt to v0.37.0. Built with Go 1.27.2, which fixes Go
  standard-library vulnerabilities (net/http and HTTP/2, crypto/tls,
  net/textproto, html/template). golangci-lint v2.14.0.

# Version 2.0.1 (2026-10-07)

## What's Changed

### Fixed

- **An inverter mode outside the catalog no longer freezes the mode
  select.** A code `registers.yaml` does not map (code 0 of `mode`, for
  instance) is published as `"Unknown"`, which is not one of the select's
  options: Home Assistant logged "Invalid option" at error on every change
  and kept showing the last valid mode as if it were current. The select
  and the enum sensors (inverter status, BMS status, battery mode, mode)
  now show such a value as unknown instead of an option or the English
  word "Unknown". Their option lists are unchanged.
- **A fault register no longer reads "OK" while a fault bit is set.** A
  set bit the catalog has no name for was dropped, and a field holding
  nothing else published `"OK"`. It publishes `"Unknown"` now (shown as
  unknown); named faults set beside it are still listed.
- **Charge and discharge limits above 100 A are shown.** The two numbers
  had no range, so Home Assistant applied 0–100 and discarded every
  reading above 100 A with an error. They now declare 0–6553.5 A, the
  register's own range — what the write path and the charge/discharge
  "active" switches already accepted. The percentage limits keep 0–100.
- **The inverter's reachability is current after a broker outage.** On a
  broker reconnect the cached status items were replayed with the
  inverter's `online` as it was before the outage: an inverter that
  dropped, or came back, while the broker was away was shown available
  (or unavailable) wrongly until the next read. The reconnect now reads
  the Modbus link and publishes `online` and `<name>/connected` from it
  before the replay.

### Added

- A code or fault bit the catalog does not map is logged once per
  register and value (`coordinator.unmapped_value`, with the raw value),
  so a missing catalog entry is visible.
- A test renders every Home Assistant template of the device document
  against the values the publish path really writes, in English and
  German, including the command round trips.

**Who is affected**: Home Assistant users whose inverter reports a mode
or fault bit the catalog does not know, or a current limit above 100 A,
and everyone whose broker restarted while the inverter's link changed.
On the wire only the fault value for unnamed bits changes (`"Unknown"`
instead of `"OK"`); topics, entity ids and every other payload are
unchanged. **Updating needs no other action.**

# Version 2.0.0 (2026-10-06)

## What's Changed

### Breaking

- **MQTT topics follow the
  [mqtt-smarthome 2.0](https://github.com/mqtt-smarthome/mqtt-smarthome/blob/master/SPEC.md)
  convention** (openccu-loom ADR 0083), one convention for this bridge,
  its sibling bridges and openccu-loom. A clean break with no
  compatibility switch:

  | Up to 1.11 | Since 2.0.0 |
  | --- | --- |
  | `MTEC/<serial>/now-base/grid_power/state` = `-500` | `MTEC/status/<serial>/now_base/grid_power` = `{"val":-500,"ts":…,"lc":…}` |
  | `MTEC/<serial>/<group>/<key>/set` | `MTEC/set/<serial>/<group>/<key>` |
  | `MTEC/bridge/status` = `online` / `offline` | `MTEC/connected` = `0` / `1` / `2` |
  | — | `MTEC/status/<serial>/online`, `MTEC/info`, `MTEC/maintenance/…` |

  - Every status item is a `{"val","ts","lc"}` object (`ts` the reading,
    `lc` the last change, milliseconds). Numbers are JSON numbers,
    switches JSON booleans (`true`/`false` instead of `1`/`0`), and
    enumerations carry their English token (`"on-grid"`) instead of the
    label of `LANGUAGE`. Status is published on change and on every broker
    reconnect, which now re-sends the cached values itself instead of
    waiting for the next poll (an hour for the `static` group).
  - The live groups are snake_case: `now-base` → `now_base`, likewise
    `now_grid`, `now_inverter`, `now_backup`, `now_battery`, `now_pv`. A
    `registers.yaml` of your own that still says `now-base` keeps working,
    with a catalog note at start.
  - `MQTT_FLOAT_FORMAT` no longer formats a string; it is the rounding
    precision of the published number.
  - `<name>/connected` is `2` only while the inverter answers over Modbus,
    `1` while the daemon is connected to the broker but the inverter is
    not, `0` from the last will and on a clean shutdown. The inverter's
    reachability is also the new status item `<name>/status/<serial>/online`.

  **Home Assistant users need to do nothing**: every `unique_id`, entity
  id, device identifier and the discovery topic are unchanged — proven
  against the frozen 1.11 document — and the entities follow the new
  topics on their own, history included. They now become unavailable when
  the inverter stops answering, not only when the daemon goes away
  (`connected` ≥ 2 and `online`, `availability_mode: all`). **Everything
  else that reads raw topics** — Node-RED, Telegraf, dashboards, evcc —
  must move to the new topics and read the JSON `val`.

  On every start the daemon clears the retained topics the old layout left
  for its own inverter: the old state (and any retained command) topic of
  every register it publishes, under its own name and serial, and
  `<name>/bridge/status`. Exact topics only — a sibling inverter's topics,
  another name's, and the new layout are never touched.

### Added

- **`MQTT_TOPIC` defaults to `mtec`.** It was required until now, so every
  existing installation keeps the name it configured. The README says it
  next to the option: the name is the only thing that keeps two instances
  on one broker apart.
- **`<name>/info`**, published on every broker connect: `name`
  (`go-mtec2mqtt`), `version`, `spec`, `go`, `host`, `pid`, `started`,
  `maintenance`, `modbus`, `ha_discovery`.
- **Maintenance topics, on by default**: `<name>/maintenance/set/loglevel`
  (changes the running log level), `<name>/maintenance/set/restart`
  (graceful shutdown, exit 0 — only where a supervisor restarts the
  process: systemd, Kubernetes, a container, or `MTEC_SUPERVISED=1`;
  refused otherwise and in the add-on), and the retained
  `<name>/maintenance/stats`. New keys `MQTT_MAINTENANCE` (default `true`)
  and `MQTT_STATS_INTERVAL` (default `60`, `0` = off), also add-on options.
  Anyone who may publish on the broker can use them: secure it with ACLs
  or switch them off.
- **`set` accepts the mqtt-smarthome spellings** on top of everything it
  accepted before: `{"val": …}`, switches as `true`/`false`, `on`/`off`,
  `yes`/`no` in any case, enumeration tokens in any case. Empty and
  retained payloads are ignored, and a refused or failed request is logged
  at `warn` with its topic and payload.

### Changed

- `go-hamqtt` 0.35.0 → 0.36.0, the release that carries the convention.

# Version 1.11.0 (2026-10-02)

## What's Changed

### Changed

- **Built with Go 1.27.1.** The add-on, Docker image and binaries are now
  built with Go 1.27.1. Nothing changes in configuration or behaviour for
  add-on, Docker and binary users. Building from source now requires Go
  1.27 or newer.
- **Library updates.** `go-mqtt` 1.5.1 → 1.6.0, `go-ha-catalog` 0.2.1 →
  0.3.0 and `go-hamqtt` 0.34.1 → 0.35.0, the releases built with Go 1.27.
  No configuration or behaviour change is intended.
- **Internal only: code modernised to Go 1.27 idioms** (the `go fix`
  modernizers: `reflect.TypeFor`, `errors.AsType`, `strings.Cut`,
  `maps.Copy`, `new(expr)` and flattened embedded-struct literals in the
  discovery builder). No feature or behaviour change; the existing
  tests, including the frozen Home Assistant discovery payload golden
  tests, pass against the modernised code.
- **Internal only: the slow coordinator timer tests now run on
  `testing/synctest`** (virtual time) instead of real sleeps, and several
  tests were adjusted accordingly. This changes the test suite only, not
  the shipped binary.

# Version 1.10.0 (2026-09-14)

## What's Changed

### Changed

- **Home Assistant discovery is now ONE retained device document**
  (ADR 0070 phase 6, step 6). Instead of 100 retained messages at
  `homeassistant/<platform>/MTEC_<key>/config`, each repeating the whole
  `device` block, the daemon publishes a single retained document at
  **`<hass_base>/device/<node-id>/config`** carrying the device block
  once, an `origin` block, and all 100 entities as components. **Home
  Assistant 2024.11 or newer is required from this release.**

  **Nothing is re-keyed.** Every `unique_id` is byte-identical to the one
  the previous release published, and `unique_id` is what Home Assistant's
  entity registry is keyed on — so entity ids, renames, icons, area
  assignments, hidden flags, history and automation references all survive
  the move untouched. The only payload differences are the ones the form
  requires: `platform` moves from the topic into each component, the
  `device` block is hoisted out of all 100 entities to the top of the
  document, and an `origin` block is added. Everything else is
  byte-identical, checked field by field against the frozen pre-upgrade
  payloads.

  **What a migrating user sees: nothing, if it goes as intended.** The
  first start after upgrading retracts the 100 per-entity configs and then
  publishes the document, in that order. It must be that order: Home
  Assistant refuses a device document while a per-entity config for the
  same `unique_id` is still retained, and refuses the per-entity config
  while the document is retained. The refusal is symmetric, produces
  nothing on the wire, and shows up as exactly one line —
  `WARNING [mqtt.entity] Received a conflicting MQTT discovery message` —
  with the entities simply not appearing.

  **If the daemon dies between the two steps**, the broker holds no
  discovery config for the device at all and its entities are *absent*
  rather than unavailable. This is self-healing: restart the daemon. A
  fresh process starts with no memory of the retraction, so it re-sends it
  (a no-op against topics the broker has already cleared) and then
  publishes the document. No manual step, no broker surgery.

  **Downgrading to 1.9.x or earlier needs one manual step, and this is a
  deliberate trade.** The document stays retained on the broker, and the
  older release republishing per-entity configs is refused by the very
  same symmetry, in the very same silence. Before rolling back, clear it:

  ```bash
  mosquitto_pub -h <broker> -u <user> -P <password> \
    -t <hass_base>/device/<node-id>/config -r -n
  ```

  Take the topic **verbatim from the daemon's own start-up log line**
  `coordinator.discovery_bundle_built`: `<node-id>` is the inverter serial
  slugged (lower-cased, every character outside `a-z0-9-` folded to `_`),
  not the raw serial, and `<hass_base>` is `HASS_BASE_TOPIC`
  (`homeassistant` unless you changed it). `-u`/`-P` are required on an
  authenticated broker, which the Home Assistant Mosquitto add-on is.
  The old release then re-adopts the same
  entities with their history, because nothing was re-keyed. The
  alternative — keeping the daemon able to unwind its own migration — was
  rejected: it would mean shipping a rollback path that only the *new*
  binary can run, which is exactly the binary a rolling-back user has
  stopped using.

  **Running two daemons against two inverters changes shape.** The
  document topic is keyed on the inverter serial, where the per-entity
  topics were not, so the two instances no longer publish to the same
  topics and cannot retract or overwrite each other. Their entity
  `unique_id`s are still identical by default, though, and Home Assistant
  binds each identity to whichever device declared it first. Set
  `HASS_UNIQUE_ID_INCLUDE_SERIAL: true` on **both** instances (it rewrites
  every `unique_id` and orphans the existing entities — a deliberate
  one-way change) before upgrading.

  **Known limitation (F17):** when an entity leaves the catalogue, the new
  document simply omits it — and Home Assistant removes a component only
  when its entry is *present* carrying a platform and nothing else. This
  daemon keeps no memory of the previous document, so it cannot write that
  entry, and the withdrawn entity lingers.

  It lingers as **available**, not unavailable — which is worse and is
  corrected here from the previous wording. Its `availability` list still
  points at `MTEC/bridge/status`, which says `online`, so nothing about it
  looks dead; it simply stops updating, or, if the register is still
  polled, keeps updating while belonging to no entity the catalogue
  declares (the poll loop is group-driven and reads no discovery hint).

  It is reachable by ordinary operator action, because `registers.yaml`
  ships next to the binary and is meant to be edited: deleting a register,
  clearing its `group`, renaming its `mqtt:` key, changing
  `hass_component_type` from `number` or `select` to `sensor` (strands one
  entity) or from `switch` to `sensor` (strands two), or a one-character
  typo that makes the entry fail validation. It does not depend on the
  configured language — both language bundles carry identical component
  keys.

  **Workaround, both steps:** Home Assistant only offers the delete
  affordance once the entity is no longer *provided*, so first restart
  Home Assistant (or reload the MQTT integration), then delete the entity
  from the device page. Under the per-entity form the orphan sweep handled
  this without a manual step; that capability is lost by the move and is
  tracked as a follow-up.

  **Upgrade both instances together if you run two.** An upgraded
  instance's orphan sweep used to judge a sibling's retained per-entity
  configs by the MQTT root alone, which two default-configured instances
  share — and once the upgraded one publishes a device document instead of
  100 per-entity configs, every one of the sibling's configs becomes an
  orphan by its own rule. A staggered upgrade would therefore have deleted
  the not-yet-upgraded sibling's entire fleet, permanently. Fixed below.
  The reverse direction was always safe: an old instance's sweep declines
  a device document, because a bundle payload carries no top-level
  `unique_id`.

  **Two further residuals, small and stated:** replacing the inverter
  yields a new serial and therefore a new document topic, and the old
  document stays retained forever (the sweep declines bundle topics and
  the retraction only reaches per-entity ones) — clear it by hand, as for
  a downgrade. Changing `HASS_BASE_TOPIC` leaves the document behind in
  the same way; that was already true of the per-entity form.

  The orphan sweep still runs and still clears per-entity configs left by
  earlier releases — including entities withdrawn *before* the upgrade,
  which the retraction cannot reach because they are in no document. It
  remains as narrow as ever: four-segment topics only, the five platforms
  this daemon emits, the `MTEC_` unique-id namespace, and a second check
  on the retained payload. It explicitly does **not** claim device
  documents, so a sibling instance's fleet is never touched.

### Fixed

- **The device document could be published while the per-entity configs it
  replaces were still retained, leaving the device with no entities at
  all.** The retract-then-publish ordering the migration depends on was
  sound within one broker connection, but `publisher.Runtime` remembered
  which configs it had retracted for the whole *process* while a QoS 0
  success is only good for the *connection* it was written on. A
  connection that dropped between the retractions and the document
  therefore lost both — and the in-process retry skipped the retractions
  the broker never applied and published the document anyway. Home
  Assistant refuses that with one `WARNING [mqtt.entity] Received a
  conflicting MQTT discovery message` in its own log: no entities, nothing
  on the wire, nothing in this daemon's log. The Home Assistant plane is
  now rebuilt on every (re)connect, so nothing it remembers can describe a
  connection that is gone.

- **After a broker lost its retained store, the device document was never
  republished** — a regression against 1.9.x. Two gates held it shut and
  no reconnect hook cleared either: the daemon's own "discovery sent" flag,
  and the library's record of the document's bytes. Home Assistant showed
  no entities for the device until the *daemon* was restarted. The
  reconnect hook already reset the state plane for exactly this reason;
  the discovery plane is now reset with it.

- **A staggered upgrade of two instances could delete the
  not-yet-upgraded one's entire fleet.** With the shipped defaults two
  daemons against two inverters publish the same per-entity config topics,
  and the ownership check accepted any retained config whose `state_topic`
  sat under the shared MQTT root. Once the upgraded instance published a
  device document instead of 100 per-entity configs, every one of the
  sibling's became an orphan by its own rule, and the sweep cleared them
  permanently. Ownership now requires the retained config's `state_topic`
  to sit under *this* inverter's serial, unconditionally.

- **The orphan sweep could run when no document had reached the broker.**
  Its guard asked whether the document had been *built* while its log line
  said "published". The two come apart exactly when it matters — a valid
  document whose publish failed — and the sweep then deleted the working
  entities of the release being upgraded from with nothing published to
  replace them.

- **A device document too large for the broker is now refused before the
  retraction rather than after it.** go-mqtt enforces the broker's
  advertised maximum packet size, but it did so once the 100 per-entity
  configs had already been cleared. The size is checked up front and a
  document that does not fit withholds the migration, leaving the
  installed base working. (This fleet's document is ~50 KB; every common
  broker default accommodates it, a hardened `max_packet_size 65535` does
  not.)

- **`HASS_BASE_TOPIC` written with a trailing slash broke the Home
  Assistant birth subscription.** The daemon built `<base>/status` by
  concatenation while the discovery library trims the slash, so a base of
  `homeassistant/` had the daemon listening on `homeassistant//status`
  while Home Assistant announces on `homeassistant/status` — an empty
  topic level is legal and distinct, so the two never met. The visible
  effect was that after every Home Assistant restart the entities stayed
  gone until the daemon was restarted, silently in both logs. The value is
  normalised at the config boundary and the topic now comes from the
  library's own function.

- **Documentation.** The rollback command's topic was wrong or
  underspecified in every place it appeared (the node id is the inverter
  serial *slugged*, not the raw or merely lower-cased serial;
  `HASS_BASE_TOPIC` was never mentioned; the add-on copy omitted the
  broker host and credentials every Supervisor user needs). `addon/DOCS.md`
  claimed the daemon has no native TLS — it does, via `MQTT_SSL`; only the
  add-on's option list omits it. The stranded-entity limitation above said
  "unavailable, forever" when the stranded entity in fact reads
  *available*. All corrected.


- **Every Home Assistant entity now has an availability source, and the
  daemon's status topic left Home Assistant's tree** (ADR 0070 phase 6,
  step 2b). These were two defects that hid each other. The daemon has
  always maintained a retained `online`/`offline` marker — and **none of
  the 100 discovery payloads referenced it**, so on a crash (SIGKILL, OOM,
  power cut) every entity kept showing the last value it ever saw instead
  of going unavailable. Because nothing read the topic, nothing had ever
  surfaced the second problem: it was published to
  `<hass_base>/status/lwt`, i.e. `homeassistant/status/lwt` by default —
  inside Home Assistant's *own* birth tree, one level under the topic this
  same daemon subscribes to.

  The marker now lives at **`MTEC/bridge/status`**
  (`<MQTT_TOPIC>/bridge/status`), the daemon's own tree, and every
  discovery payload declares it as its single availability source
  (`availability_mode: all`, payloads `online` / `offline`). Fixing either
  half alone would have been wrong: moving the topic leaves it read by
  nobody, and adding the reference alone points 100 entities into Home
  Assistant's birth tree.

  **What an operator does about the old topic: nothing.** The daemon
  publishes an empty retained payload to `<hass_base>/status/lwt` on every
  connect, which is MQTT's retraction, so the stale retained `online`
  disappears from the broker by itself. The one thing to check is an
  automation, dashboard card or second MQTT consumer that *watched* the
  old topic — that must be repointed at `MTEC/bridge/status`. Entity IDs,
  unique IDs, device identifiers, state topics and command topics are all
  unchanged; nothing is re-keyed and no entity is orphaned.

- **State is now published retained** (ADR 0070 phase 6, step 2a). Until
  now every value went out non-retained, so a subscriber that connected
  between two polls — Home Assistant after a restart, most of all — saw
  `unknown` until the next cycle: up to five minutes for the `day` and
  `total` groups and **up to an hour** for `static`. Discovery was already
  retained, so the entities existed; they just had no value. They now show
  their last known reading immediately. QoS is unchanged at 0.
- **A nil reading can no longer retract an entity's value.** An empty
  payload on a retained topic is MQTT's retraction — the broker deletes the
  stored message instead of replacing it — and `formatValue(nil)` renders
  exactly that. No decode path produces a nil today, which is why this was
  inert while state was non-retained; the publish path now refuses an empty
  payload outright (logged as `coordinator.empty_payload_skipped`) rather
  than deleting the value. This is why retain was not flipped on its own.

- **A `hass_component_type` this bridge cannot build is now reported
  instead of silently producing nothing.** `button` was a declared
  platform dispatched to an empty case: a register asking for one would
  have been polled and had its state published while no entity ever
  appeared in Home Assistant, with nothing in the log. No shipped register
  declares it, so this was a trap for the next catalog edit rather than a
  live defect — a `button` body without a `command_topic` is rejected by
  Home Assistant outright. The platform declaration is gone and any
  unsupported component type is logged as `coordinator.discovery_diag`.

### Changed

- **The runtime now publishes through `go-hamqtt` — state, birth/LWT, the
  command router and the orphan sweep** (ADR 0070 phase 6, steps 4 and 5).
  Step 3 proved the shared library reproduces every published byte while
  publishing nothing; this is where that path takes over. Discovery stays
  in the per-entity form — no device bundle is published yet — and no
  topic, payload, QoS or retain flag moves. The two behaviour changes an
  operator could notice are both below.

  - **State and discovery are now de-duplicated.** A value byte-identical
    to the one the broker already retains is not written again. This
    daemon previously re-published every value of a group on every poll
    cycle: roughly **11 136 messages an hour** on the shipped cadences,
    nearly all of them unchanged. Groups like `config`, `day`, `total` and
    most of `static` are near-constant and will now publish once per
    process or once per change. Anything downstream that counted
    *messages* rather than reading the retained value — a second MQTT
    consumer, a Node-RED flow triggered on message rather than on change —
    will see far fewer of them. The same gate applies to the 100 retained
    discovery configs on a Home Assistant birth: an unchanged fleet now
    costs zero writes instead of 100.
  - **A reconnect rewrites the whole fleet once.** If the broker came back
    without its retained store, every entity would otherwise stay blank
    until its value happened to change — which for `static` and `total` is
    effectively never. The (re)connect hook reopens the de-duplication
    gate, so the next poll writes everything once and is de-duplicated
    again afterwards.

  **QoS is unchanged at 0**, deliberately and now explicitly. The library's
  default is QoS 1 and its `QoS` zero value means *unset* rather than
  *QoS 0*, so the wiring states `publisher.QoSAtMostOnce` for state and for
  discovery, and `QoSAtLeastOnce` (1, likewise unchanged) for the command
  subscription. Said here because a reader who knows the library's default
  will assume it moved.

  Two smaller things that are new rather than preserved: the boot now
  **fails** if anything this daemon publishes would fall inside its own
  `/set` subscription and be echoed back into its own command handler
  (there was no such guard, and it was checked by hand), and the command
  subscription carries MQTT 5.0's *No Local* so the broker will not return
  this client's own publishes to it. Retained messages on a command topic
  are still dropped, the bounded drop-oldest write queue is still what
  serialises writes, and the Home Assistant birth handling — including its
  5-second retry of a failed discovery batch — is unchanged.

  **The one wire-visible change**: the orphan sweep's snapshot
  subscription is now `homeassistant/#` for the ~2 seconds it is open,
  where it was `homeassistant/+/+/config`, because the library parses all
  three discovery topic forms through one window. It still retracts only
  configs whose topic *and* retained payload are both this daemon's, and
  the pass itself is report-only — this daemon chooses the list. Measured
  over the real catalogue against a broker holding a mixed discovery tree:
  108 retained configs offered, 100 claimed, **1** retracted. See
  [notes/adr0070-phase6-steps45-results.md](./notes/adr0070-phase6-steps45-results.md).

- **`go-hamqtt` v0.31.0 → v0.32.0.** v0.32.0 narrows
  `discovery.Validate`'s duplicate-`unique_id` check to key on
  `(platform, unique_id)`, mirroring Home Assistant's own
  `(domain, platform, unique_id)` registry index. This bridge publishes
  nine `unique_id`s twice, under two platforms each (a writable register
  also gets a read-only sensor view), and a test added in the previous
  release pinned the library's refusal of that inside a device bundle. It
  is now accepted, in both shipped languages — which means the later
  bundle migration needs no catalogue change and neither of the two
  fallbacks that had been planned for it. No user-visible effect in this
  release: nothing publishes a bundle yet.

- **The state and command topic were built in five places; now they are
  built in one.** The config payload's `state_topic`, the poll loop's
  publish, the command topic, and the two synthetic charge/discharge
  switches each composed the string themselves, and nothing compared them.
  A divergence would have left entities pointing at topics nobody
  publishes to — permanently `unknown`, with nothing in the log. All five
  now render through one function, and the pinned payloads and topic tree
  are byte-identical across the change.

- **Added `github.com/SukramJ/go-hamqtt` v0.31.0 (MIT) as a dependency**,
  for a parallel Home Assistant discovery rendering path that is not yet
  wired to anything (ADR 0070 phase 6, step 3). The shipped builder still
  produces every published byte; the new path exists so the migration's
  later steps are switch-overs with a test behind them. Measured result:
  the shared library reproduces **all 200** discovery payloads (100
  entities x `en`/`de`) byte for byte against the pinned goldens, and all
  200 pass Home Assistant's discovery schemas — which this bridge's output
  had never been checked against before. No user-visible effect: nothing
  new reaches a broker, the publish path is untouched, and no topic,
  payload, QoS or retain flag moves. See
  [notes/adr0070-phase6-step3-results.md](./notes/adr0070-phase6-step3-results.md).
- **`go-mqtt` v1.3.0 → v1.5.1**, and the hand-rolled MQTT session is gone.
  v1.4.0 added `mqtt.SplitClient`, which is what this daemon's private
  `mqttSession` struct did — breaker on the publish path, raw client on
  the subscribe path — so the struct and its two tests were deleted in
  favour of the library's. v1.5.0/v1.5.1 added MQTT 5.0 Subscription
  Identifiers and made dispatch of an identifier-less PUBLISH fail closed;
  this daemon never asks for an identifier, so every one of its
  subscriptions stays unstamped and dispatch is unchanged. No user-visible
  effect: same topics, same payloads, same QoS.
- **Dropped the dead `object_id` discovery key.** Home Assistant's MQTT
  discovery schemas are `extra=REMOVE_EXTRA`: an undeclared key is
  discarded on arrival, silently and without a log line. Measured against
  the schemas of HA 2026.9, `object_id` is accepted by **0 of the 32 MQTT
  platforms**; its replacement `default_entity_id` by 28. Every discovery
  payload this bridge emits already carried `default_entity_id` with the
  same seed, so the key was pure dead weight in every retained config —
  and misleading to anyone reading those payloads. No user-visible effect:
  Home Assistant was already dropping it.
- **The program is now MIT-licensed.** This repository distributes two
  separately authored works, and until now both carried LGPL-3.0-or-later
  because the whole of it was described as a derivative of
  `croedel/MTECmqtt`. That is accurate for the register catalogue and not
  for the program: measured against the Python original, the Go source
  shares 5 function names out of 177 (all generic — `connect`,
  `initialize`, `readRegister`, `appendSensor`, `appendBinarySensor`), has
  no corresponding architecture, and carries over no source. It is an
  independent implementation by its own author and is licensed accordingly.
- **`registers.yaml` stays LGPL-3.0-or-later**, with Christian Rödel's
  copyright intact, in its own [LICENSE.registers](./LICENSE.registers). The
  catalogue is his reverse-engineering work: 86 of 86 register keys and
  display names are his, in his ordering. It is read from the filesystem at
  run time and is not compiled into the binary, so the two works stay
  separable.
- **[NOTICE.md](./NOTICE.md)** records the provenance of each part and the
  measurements the split rests on.

# Version 1.9.0 (2026-08-16)

## What's Changed

### Fixed

- **Fault/alarm flags decoded with the wrong bit semantics** — the
  `hass_value_items` keys of the BIT registers (fault_flag_1/2, BMS
  error/protection/alarm) are bitmasks, but the decoder treated them as
  bit *positions*. A real "Mains Lost" fault published as `OK`, other
  faults carried a neighbour's label, and every mask ≥ 64 could never
  fire. Unparseable bit fields now report `Unknown` instead of a
  fail-open `OK`. (Inherited from the Python ancestor, which has the
  same bug.)
- **`curl | bash` installer was broken for every release since v1.2.0**:
  the download URL used the bare version as the release tag
  (`…/download/1.8.0/…` → 404); it now uses the real `v`-prefixed tag
  with a bare-tag fallback for the old pre-`v` releases, and backs up an
  existing systemd unit instead of silently overwriting hand edits.
- **Battery temperature registers (33003/33009/33011) are now signed
  (I16)** — −0.5 °C used to publish as 6553.1 °C straight into HA
  long-term statistics. Positive readings are unchanged. (Deliberate
  divergence from `aiomtec2mqtt`, which still decodes them unsigned.)
- **Enum sensors now advertise the mandatory `options` list** in their
  HA discovery payload (inverter/BMS status); the BIT fault-flag sensors
  drop `device_class: enum` (their comma-joined fault lists cannot be
  enumerated) and publish as plain text sensors — label conversion is
  now keyed on `hass_value_items`, not on the device class.
- **Pseudo-registers are no longer computed from incomplete reads**: a
  failed cluster read used to feed 0 into `consumption`/`autarky`/
  `own_consumption`, publishing confidently wrong values into HA
  statistics; affected pseudo-registers are now skipped for that cycle.
- **Discovery republish is reliable**: `discoverySent` is only latched
  after every config published successfully and no HA birth arrived
  mid-publish — a broker brownout during startup no longer leaves HA
  without entities until the next restart.
- **Write path hardening**: a full write queue now drops the oldest
  command instead of the newest (an HA slider ends on its target value,
  not a stale intermediate), web UI writes are serialized through the
  same queue as HA commands, transient Modbus errors are retried, a
  failed startup subscribe retries with backoff instead of killing the
  daemon, and the discovery-reconcile unsubscribe retries instead of
  leaking a permanent `homeassistant/+/+/config` subscription.
- **Modbus transport**: a cancelled caller's deadline hook can no longer
  fire late and poison the *next* healthy transaction; `IsConnected()`
  answers instantly instead of blocking on an in-flight transaction (up
  to `MODBUS_TIMEOUT`); `Close()` interrupts in-flight I/O for a prompt
  shutdown; MQTT write payloads are whitespace-trimmed.
- **Register catalog loader** now rejects type/length contradictions
  (e.g. `U32` with `length: 1` used to fail on every poll with no
  startup diagnostic), warns about unknown YAML fields (a `writeable:`
  typo was silently ignored), rejects explicit `scale: 0`/`length: 0`
  and duplicate addresses via leading zeros; `U32` decodes via `int64`
  (no more wrap to −1 on 32-bit/armv7 builds); string registers strip
  `0xFF` padding (no more `ÿÿÿÿ` serial numbers in topics and HA device
  identifiers).
- **Config loading**: an explicit `REFRESH_*: 0` now fails validation
  instead of being silently replaced by the default, presence checks are
  case-insensitive (lowercase keys no longer lose explicit zeros),
  `MTEC_*` env values are whitespace-trimmed, and a merge failure names
  the applied env keys. `config-template.yaml` no longer documents the
  invalid `binary` framer or a one-space `MQTT_LOGIN`.
- **Web UI**: all routes now carry a write deadline (slow-read clients
  can no longer pin goroutines/file descriptors forever — previously
  only SSE and the write endpoint were protected), `web.listening` is
  logged only after a successful bind, the CSRF origin check trusts
  `Sec-Fetch-Site: same-origin` (robust behind the HA Ingress proxy),
  raw Modbus transport errors stay in the server log instead of the API
  response, JSON encode failures are logged, and the frontend i18n no
  longer passes user input as a `String.replace` replacement pattern.
- **mtec-util** now supports the env-only (`MTEC_*`) configuration mode
  like the daemon, connects lazily (catalog listing works offline; no
  more silent multi-second connect before the menu) with a visible
  "connecting…" notice, and gained `--version`.
- **CI/workflows**: `workflow_dispatch` tag inputs are passed via `env:`
  (expression-injection fix), image/release workflows only trigger on
  `v*.*.*` tags (an arbitrary tag can no longer overwrite `:latest`),
  and a new `audit` CI job runs `make vuln` + `make licenses` on every
  push — the license/vulnerability gates previously existed only as
  local Makefile targets.
- **Toolchain updated to Go 1.26.6**, fixing four reachable stdlib
  vulnerabilities (GO-2026-6090, GO-2026-6089, GO-2026-5972,
  GO-2026-5856) present when building with 1.26.4.

### Added

- **`HASS_UNIQUE_ID_INCLUDE_SERIAL`** (config + add-on option, default
  off): opt-in serial-scoped HA unique_ids (`MTEC_<serial>_<key>`) so
  several daemon instances — one per inverter — can share one Home
  Assistant installation without overwriting each other's retained
  discovery configs. Enabling it on an existing install creates fresh
  entities and orphans the old ones (no unique_id migration in MQTT
  discovery), hence the explicit opt-in.
- **`mtec2mqtt --healthcheck`** probes the local web UI health endpoint
  (exit 0/1); the Docker image now ships a matching `HEALTHCHECK` so
  restart policies can detect a hung daemon.
- **linux/arm (armv7) release binaries** — `make release` and the
  installer now cover 32-bit ARM, matching the Docker image and HA
  add-on architectures.

# Version 1.8.0 (2026-08-16)

## What's Changed

### Changed

- **MQTT client updated to `github.com/SukramJ/go-mqtt` v1.3.0**, an
  audit release fixing 42 findings in the transport. No API changes
  were needed on this side — `TCPConfig`, `Lifecycle`, and `Breaker`
  usage here compiles and behaves unchanged.
- **Reconnect flap damping is on by default now** (new
  `LifecycleConfig.FlapWindow`, defaulting to 10s, applies
  automatically since the daemon builds its lifecycle from
  `mqtt.DefaultLifecycle()`): if the broker link dies again within 10s
  of a (re)connect, the daemon now backs off exponentially instead of
  reconnecting immediately. A broker that stays up longer than that
  between drops sees no change.
- **The publish-side circuit breaker no longer opens on client-side
  validation errors** (malformed topic/payload) — only genuine
  broker-side ack failures trip it now, so a single bad outbound
  publish can no longer stall unrelated publishes behind
  `mqtt.ErrCircuitOpen`.
- Graceful shutdown (`mqttLifecycle.Stop`) no longer risks a spurious
  reconnect racing the intentional disconnect.

# Version 1.7.0 (2026-07-07)

## What's Changed

### Fixed

- **Daemon hardening — 25 audit findings fixed across the whole stack**
  (#31). Highlights: the coordinator no longer replays retained `/set`
  commands to the inverter on restart, validates the inverter serial
  before splicing it into MQTT topics, fixes a `topicBase` data race,
  and actually republishes discovery on the HA birth message; Modbus
  honors context cancellation during in-flight I/O, validates FC03
  response lengths, and retries the initial connect with backoff;
  `registers.yaml` is validated at load (address space, types,
  duplicate keys, MQTT wildcards) and clusters are capped at the
  125-register FC03 limit; the web UI gets idle/read/SSE deadlines and
  clean shutdown; startup retries MQTT with backoff, exits 0 on clean
  SIGTERM, and publishes the retained LWT online/offline correctly;
  `mtec-util` enforces the write guard and scale coercion on the
  direct write path. MQTT topic layout, config keys, and HA discovery
  payloads are unchanged.

### Changed

- **MQTT client updated to `github.com/SukramJ/go-mqtt` v1.2.0**, a
  hardening release fixing 28 audit findings in the transport:
  serialised connect/disconnect, generation-counted send quota and
  packet-id allocator (no cross-reconnect leaks), typed ack waiters
  that reject forged/mismatched acknowledgements, and spec-correct
  resumed-session replay ordering. No API or behavior change for
  well-behaved brokers.
- Dependency and GitHub Actions updates (#30).

# Version 1.6.2 (2026-07-06)

## What's Changed

### Fixed

- **Home Assistant entity ids now match the Python `aiomtec2mqtt`
  scheme.** 1.6.1 seeded the `entity_id` from the short mqtt topic key
  (`grid_a`, `mode`, `pv_1`, `backup_day`, …), which diverged sharply
  from the established ids. The Python reference sets no `object_id` and
  lets HA build the id from the register **name**, so the seed is now the
  slugified English register **name** to match — e.g. register `grid_a` /
  "Grid power phase A" → `sensor.<device>_grid_power_phase_a` instead of
  `sensor.<device>_grid_a`. The English name (never the localised display
  name) keeps ids language-independent; `unique_id` / MQTT topics still
  key on the mqtt suffix, so no existing entity is renamed.

# Version 1.6.1 (2026-07-06)

## What's Changed

### Fixed

- **Home Assistant entity ids no longer follow the translated friendly
  name.** 1.6.0 published only `default_entity_id` to seed the
  `entity_id`, but current HA Core does not yet apply that option
  reliably in MQTT discovery (home-assistant/core#157241) — it falls back
  to slugging the localised `name`, so with `LANGUAGE: de` the entity ids
  came out German (e.g. `sensor.netzleistung`). The discovery payloads now
  publish **both** seeds: `object_id` (`"<key>"`, still honoured by
  today's HA) and `default_entity_id` (`"<domain>.<key>"`, its successor
  for HA Core 2026.4+ once `object_id` is removed). Both are derived from
  the language-independent register key (optionally the device-name slug),
  never the translated name, so entity ids stay English while only the
  display name follows `LANGUAGE`. `unique_id` is unchanged, so no
  existing entity is re-created.

# Version 1.6.0 (2026-07-06)

## What's Changed

### Added

- **Optional device name.** A new `DEVICE_NAME` config key (add-on option
  `device_name`, env `MTEC_DEVICE_NAME`) lets you give the inverter a
  friendly name. When set it becomes the Home Assistant device name
  (instead of the generic "MTEC EnergyButler") and is slugged into every
  entity's entity-id seed, so Home Assistant seeds fresh entity ids like
  `sensor.<device_name>_grid_power` — handy to tell multiple inverters
  apart. The seed is always the English register key (never the localised
  friendly name), so entity ids stay language-independent; only the
  display name follows `LANGUAGE`. The entity `unique_id` is deliberately
  left unchanged, so enabling this on an existing install does not orphan
  established entities or lose their history/customisations — only newly
  created entities pick up the nicer id (the seed only sets the initial
  id; HA tracks entities by `unique_id`). Leaving it empty preserves the
  previous identity exactly. The MQTT topic tree also stays keyed on the
  inverter serial regardless, and the device-registry
  `identifiers`/`serial_number` stay the serial, keeping the device entry
  stable across a rename.

### Changed

- **Home Assistant discovery migrated off the deprecated `object_id`
  option.** HA Core deprecated the `object_id` discovery option in 2025.10
  in favour of `default_entity_id` and removes it in 2026.4, so the
  payloads switched to publishing `default_entity_id` (`"<domain>.<key>"`)
  to seed the `entity_id`. (Superseded by 1.6.1, which also re-adds
  `object_id` — see above.)

# Version 1.5.0 (2026-07-04)

## What's Changed

### Changed

- **MQTT publishes are circuit-protected.** Upgraded to `go-mqtt` v1.1.0
  and adopted its new `Breaker` decorator on the coordinator's publish
  path: during a degraded-broker phase (TCP link up, acknowledgements
  missing) publishes fail fast with `ErrCircuitOpen` instead of each
  stalling on the full ack timeout. After 5 consecutive broker-side
  failures the circuit opens; after 30 seconds a single half-open probe
  tests recovery, and one success closes the circuit again. Local
  conditions (caller cancellation, oversized packets) never trip it.
  Every state transition is logged as a `mtec2mqtt.mqtt_breaker_state`
  warning. Subscriptions are deliberately not gated — they carry their
  own SUBACK-bounded wait and must keep working while the publish side
  is browned out. The lifecycle's reconnect loop remains in charge of
  the link itself.

# Version 1.4.0 (2026-07-04)

## What's Changed

This release hardens the Modbus write path and codec against malformed
input and anchors the transport with fuzz targets and poison-path tests.

### Fixed

- **`NaN` write payloads no longer silently write 0.** A `nan` value sent
  to a writable register's MQTT command topic slipped past the range
  checks (NaN compares false against every bound) and `uint16(NaN)` put 0
  on the wire — e.g. silently resetting a mode register. Such payloads are
  now rejected with a parse error, as are `+Inf`/`-Inf`.
- **Overflowing write payloads no longer wrap back into range.** A huge
  integer payload (e.g. `1844674407370955162` on a scale-10 register)
  overflowed int64 during scaling and could land back inside `0..65535`,
  writing an unintended value instead of failing. The bound is now checked
  before the multiplication.

### Changed

- **FC03 responses with a zero byte-count are rejected.** The Modbus spec
  requires at least one register in a read-holding response; a zero
  byte-count now fails decoding instead of yielding an empty result.
- **Upgraded to `go-mqtt` v1.0.0 — MQTT 5.0 is now the wire default.** The
  bridge negotiates MQTT 5.0 with the broker unless the code is pinned back
  to 3.1.1 via `TCPConfig.ProtocolVersion` (see the updated `MQTT`
  compatibility note in the README); brokers that only speak 3.1.1 keep
  working via that opt-out. Reconnects are now event-driven instead of
  polling `IsConnected()`, so a dropped link is retried immediately instead
  of waiting for the next poll tick. Command-topic subscriptions now block
  until the broker's SUBACK and a rejected filter is a hard startup error
  instead of a log line that was easy to miss. Publishing while the link is
  known to be down now fails fast instead of riding out the full ack
  timeout. The underlying client also gained full QoS 0/1/2 support in both
  directions (this bridge still only publishes/subscribes at QoS 0/1).

### Added

- **Fuzz targets for the Modbus codec.** Four `go test -fuzz` targets pin
  the hand-rolled MBAP codec's invariants (accepted headers/PDUs must be
  internally consistent, frames must round-trip); their seed corpora run
  as part of every `go test`.
- **Transport poison-path tests.** The mock Modbus server can now mutate
  responses (wrong transaction-id, wrong unit-id, bad protocol-id,
  truncated frame), asserting the client tears the connection down and the
  next call observes `ErrNotConnected` — the contract the coordinator's
  resilience layer relies on. Statement coverage: `internal/modbus/protocol`
  74 % → 100 %, `internal/modbus` 80 % → 97 %.

# Version 1.3.2 (2026-07-03)

## What's Changed

### Changed

- **Adopted `go-mqtt` v0.2.0.** Picks up the retained `MessageHandler` flag,
  per-filter QoS replay on reconnect, and a hardened ping watchdog — clients no
  longer see spurious `ping_timeout` reconnects.

# Version 1.3.1 (2026-07-02)

## What's Changed

### Docs

- Updated stale `internal/mqtt` documentation references to point at the
  extracted `github.com/SukramJ/go-mqtt` module (no functional change).

# Version 1.3.0 (2026-07-02)

## What's Changed

This release hardens the MQTT / Modbus / web surfaces and extracts the MQTT
client into a shared module.

### Security

- **MQTT frame-size cap.** The MQTT read path capped an incoming frame's
  `remaining length` only at the 256 MiB wire maximum and allocated the body
  buffer unconditionally, so a malicious or malfunctioning broker could force a
  multi-hundred-megabyte allocation per frame (OOM/DoS). Frames larger than
  1 MiB are now rejected before any allocation.
- **Web write-endpoint CSRF guard.** `POST /api/write` (which writes to the
  inverter) accepted any Content-Type, so a cross-site form/fetch could trigger
  a register write with the browser auto-attaching Basic-Auth credentials. It
  now requires `application/json` and rejects cross-site / cross-origin
  requests.
- **Web security headers.** `X-Content-Type-Options`, `Referrer-Policy` and a
  strict `Content-Security-Policy` are now set on every response (no
  `frame-ancestors`, so Home Assistant Ingress embedding keeps working).

### Added

- **Opt-in MQTT TLS.** New `MQTT_SSL` (and `MQTT_SSL_INSECURE` for
  operator-controlled self-signed certificates) config keys — MQTT credentials
  previously always crossed the wire in clear text. TLS always verifies the
  broker certificate (correct `ServerName`, TLS 1.2 minimum) unless explicitly
  disabled; defaults keep existing plain-TCP setups unchanged.
- **Rejected MQTT subscriptions are surfaced.** A broker SUBACK failure code
  (`0x80`) is now decoded and logged instead of silently leaving a command
  topic undelivered.

### Fixed

- **Register decode crash guard.** A `U32` / `S32` / `I32` register
  mis-declared with `length: 1` in `registers.yaml` would index out of bounds
  and panic the decoder; it now returns a bounds error instead.

### Changed

- **MQTT client extracted to `github.com/SukramJ/go-mqtt`.** The hand-rolled
  MQTT 3.1.1 client that lived under `internal/mqtt` is now the shared
  `go-mqtt` module (v0.1.0), used by all four `go-*2mqtt` bridges, so a fix
  lands once instead of drifting across four copies. No behavioural change for
  this daemon.

# Version 1.2.2 (2026-07-02)

## What's Changed

### Fixed

- MQTT half-open connections are now detected and recovered. The keep-alive loop
  sent PINGREQ but never checked that the matching PINGRESP came back, and the
  read loop runs without a read deadline — so a broker/network drop without a TCP
  FIN/RST (e.g. a Mosquitto or Home Assistant restart) left the read loop blocked
  in `ReadFrame` forever: the socket was never torn down, no reconnect happened,
  and QoS-1 publishes timed out with `context deadline exceeded` on the dead
  socket until a manual restart. A PINGRESP watchdog now declares the connection
  lost when a keep-alive ping goes unanswered, so the existing reconnect logic
  re-dials automatically (within one keep-alive interval).

# Version 1.2.1 (2026-07-01)

## What's Changed

### Fixed

- **Add-on invisible in Home Assistant.** After adding the repository the
  add-on never appeared in the store: the manifest `addon/config.yaml` had
  been excluded from git by the repo's blanket `config.yaml` `.gitignore`
  rule (intended only for the operator's runtime config), so it never
  reached `main`. Without a `config.yaml` the Supervisor does not recognise
  `addon/` as an add-on. The rule now negates the add-on manifest
  (`!/addon/config.yaml`) and the file is committed, so the add-on shows up
  and installs (the `ghcr.io/sukramj/go-mtec2mqtt-addon-{arch}` images were
  already published and public).

# Version 1.2.0 (2026-07-01)

## What's Changed

Adds a first-class **Home Assistant add-on** and the container-image
deployment pipeline it depends on.

### Added

- **Home Assistant add-on.** New `addon/` manifest (`config.yaml`,
  `build.yaml`, `Dockerfile`, `README.md`, `DOCS.md`) plus a top-level
  `repository.yaml` so the daemon installs from **Settings → Add-ons →
  Add-on Store → Repositories** (`https://github.com/SukramJ/go-mtec2mqtt`).
  Add-on options are mapped 1:1 onto the daemon's config keys by
  `script/run.sh` (a bashio entrypoint) and exported as `MTEC_*` env.
  - **MQTT zero-config:** leaving `mqtt_server` empty auto-connects to the
    Home Assistant MQTT broker (the configured MQTT integration /
    `core-mosquitto`) via the Supervisor's `mqtt` service, like
    zigbee2mqtt; `hass_enable` is on by default so entities appear
    automatically via MQTT discovery.
  - The diagnostic web UI is surfaced as a sidebar panel through **Ingress**
    (no exposed port required).
- **Container-image publishing.** `docker-build-push.yml` builds and pushes
  the multi-arch distroless daemon image `ghcr.io/sukramj/go-mtec2mqtt`
  (referenced by the README's `docker run` instructions), and
  `addon-image.yml` builds the per-arch add-on images
  `ghcr.io/sukramj/go-mtec2mqtt-addon-{arch}`. Both run on tag pushes.

### Changed

- **Environment-only configuration.** When no `config.yaml` is found (or
  supplied), the daemon now builds its configuration from `MTEC_*`
  environment variables and defaults alone instead of exiting. This lets
  the add-on (and env-only `docker run`) drive every setting without
  shipping a config file; `Validate` still enforces the required values.
- **Ingress-compatible web UI.** The embedded dashboard now uses relative
  API URLs so it works both when accessed directly and behind the Home
  Assistant Ingress path prefix.

# Version 1.1.2 (2026-06-27)

## What's Changed

### Added

- **Home Assistant discovery orphan cleanup.** After publishing the
  discovery configs the coordinator now reconciles the broker's retained
  config topics against the set it just published and clears any of *our
  own* stale ones (entities removed, renamed or re-platformed across catalog
  or daemon versions) by writing an empty retained payload, so they no
  longer linger as unavailable entities in Home Assistant. Cleanup is
  guarded by `Discovery.IsOwnConfig` (unique_id in the `MTEC_` namespace and
  state topic under our MQTT root), so the discovery configs of other
  integrations sharing the discovery prefix are never touched. The pass runs
  asynchronously and is gated so only one reconcile runs at a time.

# Version 1.1.1 (2026-06-15)

## What's Changed

### Fixed

- **Localised enum/select round-trip.** With `LANGUAGE: de` the inverter
  operation-mode select showed "unknown" and set-commands were silently
  dropped: the published enum state and the write-side label→code lookup
  still used the English value-items map while the Home Assistant select
  options were German, so the state matched no option and a German option
  sent back reverse-mapped to nothing. Published enum states now use the
  localised label so they match the select options, and the write path
  accepts the English **or** German label (`Register.CodeForLabel`), so a
  translated option maps back to the device regardless of language (numeric
  codes still work too).

# Version 1.1.0 (2026-06-15)

## What's Changed

Adds full internationalisation (English default, German optional) across
the web dashboard and Home Assistant entity names, plus two new
charge/discharge "active" switch entities.

### Added

- **Internationalisation (i18n).** New `LANGUAGE` config key (`en` default
  / `de`) localises both the embedded web dashboard and the friendly names
  of Home Assistant entities.
  - Web UI strings come from embedded translation bundles
    (`internal/web/static/i18n/en.json`, `de.json`); the SPA loads the
    bundle for the configured language and formats numbers/timestamps for
    the matching locale. Static markup is keyed via `data-i18n` attributes.
  - Register names and enum value labels carry optional `name_de` /
    `hass_value_items_de` entries in `registers.yaml`, resolved per-entry
    with a fallback to English (`LocalizedName` / `LocalizedValueItems`).
- **Stable Home Assistant entity_ids under translation.** Every discovery
  payload now emits an explicit `object_id` derived from the
  language-independent MQTT key, so changing `LANGUAGE` re-labels the
  friendly name only and never re-creates an entity.
- **Charge/discharge "active" switches.** Two new HA `switch` entities
  (`charge_active` / `discharge_active`). "On" writes the configured
  amperage to the charge/discharge limit register, "off" writes 0. The last
  non-zero value is remembered on every config poll and restored on the next
  "on"; `CHARGE_ACTIVE_VALUE` / `DISCHARGE_ACTIVE_VALUE` (default 50) are the
  initial fallback. The switches are also rendered as toggles in the web UI,
  and their write path is shared between the HA command queue and the web
  API.

### Changed

- The web dashboard default language is now English (was German); German is
  available via `LANGUAGE: de`.

### Test coverage

- Config: `LANGUAGE` validation + defaulting, `CHARGE_ACTIVE_VALUE` /
  `DISCHARGE_ACTIVE_VALUE` range and defaults.
- Registers: localisation fallback (`name_de`, per-code enum fallback).
- HA discovery: stable `object_id`, German names/options, virtual-switch
  entities (topics, payloads, localised names).
- Coordinator: virtual-switch state derivation, off→restore and
  default-fallback writes, write routing, payload parsing, localised
  `Registers()`.
- Web: localisation bundles are served from the embedded asset tree.

# Version 1.0.0 (2026-05-25)

## What's Changed

First release of `go-mtec2mqtt` — a pure-Go port of the Python
[`aiomtec2mqtt`](https://github.com/SukramJ/aiomtec2mqtt) bridge for
the M-TEC Energybutler hybrid PV/battery inverter. Same YAML config,
same MQTT topic layout, same Home Assistant entities — drop-in
replacement for the Python daemon.

### Added

- **Modbus-TCP transport** with an own MBAP codec (`internal/modbus/protocol`)
  validated bit-for-bit against `pymodbus 3.13` goldenfile vectors. Sequential
  request/reply on a single TCP connection, per-call context deadline,
  connection poisoning on I/O errors so the watchdog can reconnect.
- **Pure-Go MQTT 3.1.1 client** (TCP + TLS, QoS 0/1 with PUBACK
  tracking, LWT, keepalive ping, subscription replay on reconnect)
  lifted from [`openccu-loom`](https://github.com/SukramJ/openccu-loom).
  Exponential backoff lifecycle wrapper, no external dependencies.
- **Register catalog** (`registers.yaml`) ported verbatim from
  `aiomtec2mqtt` — 94 register definitions including STR / BYTE / BIT
  / DAT types, scaling factors, value-items maps for select/enum
  registers and Home Assistant device-class hints.
- **Type-aware decoders** for every Modbus data type the inverter
  exposes (U16/S16/U32/S32/BYTE/BIT/DAT/STR), byte-for-byte
  compatible with the Python coordinator's output shape.
- **Address clustering** that folds nearby registers into single
  Modbus reads (gap ≤ 10) so the inverter's slow Modbus stack stays
  responsive.
- **Coordinator orchestration** with one polling goroutine per group
  (`base` / `config` / `secondary` round-robin / `day` / `total` /
  `static`), driven by the existing `REFRESH_*` config keys.
- **Pseudo-registers**: `consumption`, `api_date`, `consumption_day`,
  `autarky_rate_day`, `own_consumption_day`, plus the corresponding
  `*_total` set — formulas identical to the Python coordinator with
  zero-denominator guards so a brand-new day never produces `NaN`.
- **Home Assistant auto-discovery** (`internal/hass`) — emits
  `sensor` / `binary_sensor` / `number` / `select` / `switch`
  payloads with the same topic layout (`<hass_base>/<platform>/MTEC_<key>/config`)
  the upstream Python daemon uses, so HA dashboards keep working
  unchanged. 98 discovery entries from the shipped catalog.
- **Write-back path** for HA `select` / `number` / `switch`
  interactions: value-items reverse-lookup (label → code), scaling,
  uint16 narrowing — all matching the Python `WriteRegisterByMQTT`
  semantics.
- **YAML configuration** with the full schema from `aiomtec2mqtt`
  (every field documented in `config-template.yaml`) plus runtime
  override via `MTEC_<KEY>` env vars. `MQTT_FLOAT_FORMAT` translated
  from Python format specs (`{:.3f}`) to Go fmt verbs (`%.3f`).
- **Config locator** that walks `./config.yaml` → `$XDG_CONFIG_HOME/aiomtec2mqtt/`
  → `$APPDATA/aiomtec2mqtt/` → `~/.config/aiomtec2mqtt/` so an
  existing Python install can swap binaries without moving files.
- **Watchdog-driven reconnect**: Modbus transport poisons the
  connection on any I/O error; the watchdog re-dials on a 5 s tick.
  MQTT lifecycle handles its own reconnect with exponential backoff
  and replays every registered subscription.
- **Interactive register CLI** (`mtec-util`) for listing the
  catalog, reading a single register or a whole group, and writing
  a value (with confirmation prompt). Works without a Modbus
  connection for the listing options.
- **Daemon entry point** (`mtec2mqtt`) with `--config`,
  `--registers`, `--version` flags and `SIGINT` / `SIGTERM` graceful
  shutdown via `signal.NotifyContext`.
- **Multi-stage Docker build** producing a statically-linked
  `gcr.io/distroless/static-debian12:nonroot` image (CGO disabled).
  `/config` volume + `XDG_CONFIG_HOME=/config` so
  `docker run -v ./my-config:/config:ro` Just Works.
- **Makefile** with the usual targets (`build` / `test` /
  `test-cover` / `vet` / `fmt` / `fmt-check` / `check` / `docker`)
  plus build-info injection via `-ldflags`.
- **GitHub Actions CI** running `go vet` + `gofumpt -l` (lint),
  `go test -race` matrix across Linux / macOS / Windows, and a
  build smoke that checks the `--version` banner.
- **Tag-triggered release workflow**: pushing a `X.Y.Z` (or
  `vX.Y.Z`) tag extracts the matching changelog section, cross-
  compiles binaries for `linux/amd64`, `linux/arm64`, `darwin/arm64`,
  and attaches them as release assets.

### Test coverage

~165 tests across 9 packages, all `-race`-clean. Highlights:

- Modbus codec: 23 sub-tests against 13 `pymodbus`-generated
  goldenfile vectors (request/response/exception for FC03 + FC06).
- Modbus transport: 11 tests with an in-process mock Modbus-TCP
  server, including concurrent-reads-are-serialised, timeout-
  poisoning, FC06 echo mismatch.
- Register catalog: 4 loader tests (incl. smoke against the real
  `registers.yaml`), 16 decoder tests covering every data type and
  the sign-extension boundaries, 10 clustering tests.
- Config loader: 10 tests including ENV-override coercion, format-
  spec translation, multi-error aggregation.
- HA discovery: 11 tests + smoke against the real catalog (98
  entries, all round-trip through `json.Unmarshal` cleanly).
- Coordinator: 7 integration tests with stub transports covering
  STATIC init, pseudo-register publication, enum conversion, HA
  discovery, inbound `/set` command handling, watchdog reconnect,
  fail-fast-on-connect.
- MQTT transport: 35 tests inherited from `openccu-loom` covering
  the full lifecycle, codec, and reconnect scenarios.

### Verified

End-to-end against a live M-TEC Energybutler GEN3 (firmware
V27.53.5.0) and a Mosquitto broker:

- STATIC init reads `serial_no`, `firmware_version`, `equipment_info`
  correctly.
- 98 retained HA discovery entries published; HA picks up every
  entity.
- All six poll loops cycle on the configured cadence; pseudo-
  registers published alongside the raw values.
- Clean shutdown on `SIGTERM` — Modbus and MQTT both disconnect
  gracefully without leaving the inverter holding half-open sockets.

# Version 0.0.0 (2026-01-01)

Sentinel entry — anchors the changelog so the
`.github/workflows/release-on-tag.yml` workflow can compute the
"compare" range for `1.0.0`. Do not remove.
