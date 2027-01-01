# Resilience profile

What a resilience audit of this bridge starts from. It is the input of the
owner's `resilience-audit` method, which several repositories share and which
is kept outside this one. The page describes structure, promises and
decisions. It never names an open finding.

go-mtec2mqtt is one process between one M-TEC inverter (Modbus TCP) and one
MQTT broker. It runs as a Home Assistant add-on, a systemd service or a
container. The profiles of go-mqtt, go-hamqtt, go-bridgeui and go-modbus
(`notes/resilience/audit-profile.md` in each) cover what the libraries keep
and promise; this page does not repeat it. "Not stated" means that neither the
documentation nor the code answers the question. Read at v4.8.0.

## What a user would lose

Home Assistant shows the inverter as unavailable, and its energy values have a
gap. A battery that evcc holds or charges stays in that mode as long as the
bridge cannot write; the file below is what brings it back to the user's mode.

## State

| State | Where it is kept | Written when | Can it be recreated | Version mark | Code |
| --- | --- | --- | --- | --- | --- |
| Configuration | add-on: `/data/options.json`, written by the Supervisor; service: `/etc/go-mtec2mqtt/config.yaml`, `0640`; container: `/config/mtec2mqtt/config.yaml` or environment | by the user or the first run of the installer, never by the bridge | by the user | none | `internal/config/load.go`, `script/install.sh`, `script/run.sh` |
| evcc battery mode: wanted and applied mode, mode to restore, time of the command | `evcc-batterymode-<serial>.json`, `0600`, in `MTEC_DATA_DIR` (add-on: `/data`), else `$XDG_STATE_HOME/mtec2mqtt` (service: `/var/lib/go-mtec2mqtt`), else memory | before the inverter is written; temporary file, sync, rename | no; without it the mode is `unknown` and the user sets it back | `version` 1 | `internal/coordinator/evcc_store.go` |
| Operation mode, limits, switches | the inverter | on a command | belongs to the inverter | none | `internal/modbus`, `internal/coordinator/evcc.go` |
| Diagnostic reports | `diagreports` in the same data directory | when a report is kept | no | `diagreport/v1` | `diag.DataDir` |
| Register list `registers.yaml` | beside the program, or `--registers` | delivered with each release; a user may change it | yes, from the release | none | `internal/registers`, `script/install.sh` |
| Inverter last served: serial, last charge and discharge limit, former serials whose `online` is still to be cleared | `inverter-<MQTT_TOPIC>.json`, `0600`, in the same data directory | when one of them changes; temporary file, sync, rename, directory sync | the limit: from the inverter while it is not 0, else `CHARGE_ACTIVE_VALUE` and `DISCHARGE_ACTIVE_VALUE` | `version` 1 | `internal/coordinator/inverter_store.go` |
| Waiting writes | memory, at most two minutes | on a command | by the user | none | `internal/coordinator/coordinator.go` |
| Discovery document, status items, `connected`, `info`, `maintenance/stats`, `maintenance/report` | broker, retained | on a change and after every connect | yes, from the inverter | `unique_id` `MTEC_<key>`, or `MTEC_<serial>_<key>` with `HASS_UNIQUE_ID_INCLUDE_SERIAL` | `internal/hass`, `PublishOnline` |

## Supported upgrades

| From | To | Way back | Where it is promised |
| --- | --- | --- | --- |
| before 2.0 | run 2.2.0 once, then 3.0.0 or later; 2.2.0 clears the old topics and entity messages | to 1.9.x or older: clear the device document by hand | `README.md`, "Upgrading to 3.0.0"; `addon/DOCS.md` |
| 2.x | 3.0.0: three removed keys are ignored and logged; a group name with a hyphen in `registers.yaml` stops the start | not stated | `README.md`; `Removed` in `internal/config` |
| 3.x | 4.0.0: `MQTT_SSL*` became `MQTT_TLS*`; the old key stops the start and is named | not stated | `changelog.md` |
| before 4.2.0 | `MODBUS_SLAVE` is 247 when absent | not stated | `changelog.md` |
| before 4.3.0 on 32-bit ARM | no add-on image | not stated | `changelog.md` |
| before 4.5.0 | keys in lower case take effect; evcc's mode is `holddischarge`, not `hold` | not stated | `changelog.md` |
| service before 4.5.0 or 4.6.0 | run the installer again: data directory, restart command | not stated | `changelog.md` |
| before 4.7.0 during a hold | the older version kept no mode to restore; the user sets it | not stated | `changelog.md`; `docs/evcc.md` |

No `unique_id` changes over a release (`README.md`). Turning on
`HASS_UNIQUE_ID_INCLUDE_SERIAL` is one way and leaves the old entities. A
changed `MQTT_TOPIC` leaves the old topics retained (`README.md`).

## Decided by the owner

Decided on 2027-01-01. Where a table on this page says "not stated" on one of these
points, the documentation does not state it yet and this decision counts.

- **Upgrade:** from every release. Versions may be skipped. A step by hand is allowed
  where the documentation names it, for example a renamed option.
- **Way back:** only with a copy made before the update. An older release must not
  silently damage newer data. Ways back that are already documented stay valid.
- **Power cut, full disk, missing peer:** what was confirmed stays, files stay
  readable, and the service goes on without a person or a restart. If the broker
  or the device is missing at start, the bridge waits for it.

## Dependencies

| Needs | If it is gone at start | If it goes while running | Code |
| --- | --- | --- | --- |
| Valid configuration, register list, readable CA file | the process ends with exit 1 | read at start only | `cmd/mtec2mqtt/main.go` |
| MQTT broker | tried again after 1 s, growing to 30 s, without end; the web page and the polls run meanwhile, health stays 200 | go-mqtt reconnects; then `connected`, `info`, all cached status items and the discovery document go out again | `startMQTT`, `PublishOnline` |
| Inverter | tried again after 1 s, growing to 30 s, then the serial number is read every 10 s until it comes; `connected` is 1 | reconnect every 5 s, also when the connection is open and nothing answers; `connected` is 1 and `online` false, so the entities are unavailable; the serial number is checked again before anything is written, and another one ends the process; an owed `normal` is sent after the reconnect | `waitForStatic`, `modbusWatchdog`, `confirmInverter`, `evccLoop` |
| Home Assistant | after the grace time the bridge goes on | its birth message sends the document again | `internal/coordinator/coordinator.go` |
| evcc | nothing waits for it | the battery stays held, or goes back after `EVCC_BATTERYMODE_TIMEOUT` (default 0 = off) | `internal/coordinator/evcc.go` |
| Data directory | the bridge runs; mode and reports stay in memory, with a log line | the write is tried again | `evcc_store.go`, `evccLoop` |
| Free web port | logged as an error, tried again with a growing pause up to 30 s; the bridge goes on | does not apply | `internal/web` |
| Supervisor, systemd or Docker | the add-on manifest names no watchdog; systemd: `Restart=always` after 5 s; container: the user's restart policy, health check every 60 s | the same | `addon/config.yaml`, `script/install.sh`, `Dockerfile` |

On a stop the loops end first, then the commands (2 s), the inverter
connection, and `connected` 0 with the broker connection (3 s). systemd waits
10 s. A held battery mode stays on the inverter and is taken up at the next
start.

## Promises

| Event | What the documentation promises | Where |
| --- | --- | --- |
| Restart during a hold or charge | `normal` finds the way back; the timeout goes on over the restart | `docs/evcc.md` |
| `normal` fails | tried again until it is carried out, at most a minute apart | `docs/evcc.md` |
| No data directory | the mode is in memory and ends with a restart; then `unknown`, and the bridge leaves the mode as it is | `docs/evcc.md` |
| `EVCC_ENABLE` switched off during a hold | the next start returns to normal | `docs/evcc.md` |
| Installer run again | `config.yaml` is never touched; the new version is laid out beside the old one, and the old one comes back when the new one does not start; a changed `registers.yaml` is kept in `/etc/go-mtec2mqtt` | `README.md` |
| Bridge stops or dies | `connected` becomes 0 | `README.md` |
| Backup and restore, full disk, time to recover | not stated | |

## Growth

| What grows with time or use | Limit | Code |
| --- | --- | --- |
| Waiting writes | 32, the oldest goes | `internal/coordinator` |
| Battery mode files | one per serial number | `evccRecordPath` |
| Reports | 20 per kind | go-bridgeui |
| `/opt/go-mtec2mqtt.bak.<time>` | the newest one | `script/install.sh` |
| `registers.kept.<time>.yaml` | one per list the user changed | `script/install.sh` |
| Log | journal, Supervisor or Docker; the bridge writes no log file | |

## Checks that already run

The tests use a stub inverter and a broker in memory. None was found that uses
a real broker, loads a file an older release wrote, or runs for hours.

| Check | Covers | Does not cover |
| --- | --- | --- |
| `test` job: `TestEVCCRestartKeepsTheModeToRestore`, `TestEVCCTimeoutAfterRestart`, `TestEVCCPendingNormalSurvivesRestart` | a clean stop and start during a hold or an owed `normal` | a kill, loss of power |
| `test` job: `TestEVCCStoresBeforeWriting`, `TestEVCCIgnoresAForeignOrDamagedState`, `TestEVCCWorksWithoutAWritableDataDir` | order of the writes; damaged, foreign, other version; no directory | a disk that fills up later |
| `test` job: `TestReconnectPublishesTheCurrentReachability`, `TestPublishOnlineRepublishesTheCachedState`, `TestPublishOnlineReopensTheDiscoveryGate` | the broker comes back, also empty | a real broker; a commands subscription after it |
| `test` job: `TestModbusWatchdogReconnects`, `TestRunRetriesInitialModbusConnect` | the inverter is missing at start and while running | an inverter that answers wrongly or with another serial number |
| `test` job: `TestIdentityGolden`, `TestTopicGolden` | ids and topics against a stored list | what an older release itself published |
| `test` job: `TestRemovedKeysAreIgnoredAndReported`, `TestLocateFindsTheLegacyAppDir` | removed keys, the old configuration directory | a whole old configuration |
| `test` job: `internal/coordinator/resilience_test.go` | silent or replaced inverter, commands during and after an outage, switched-off evcc, limits over a restart | a real inverter |
| `test` job: `cmd/mtec2mqtt/run_test.go` | the whole daemon without a broker, with a taken web port | a broker that comes later |
| `test` job: `script/installcheck` | an update that runs out of space, does not start or is ended, with stubs for systemd | a real systemd |
| `test` job: `TestUnitRestartsAfterACleanExit`, `TestUnitHasAPlaceForTheReports` | lines of the unit | a run of the installer or the add-on |
| `test` job: `TestSecondaryIndexSurvivesCounterOverflow` | the poll order when its counter wraps | other long-run effects |
| `lint`, `build`, `audit` jobs, weekly `macos` | static checks, known vulnerabilities, licences | behaviour in an outage |

## Accepted by decision

| Limit | Where it is recorded |
| --- | --- |
| The code for versions before 2.0 is gone; 2.2.0 is the step between | `changelog.md`, 3.0.0 |
| A register taken out of `registers.yaml` leaves its entity | `README.md` |
| With the timeout at 0 the battery stays held when evcc is gone | `docs/evcc.md` |
| The restart command is refused in the add-on | `addon/DOCS.md` |
| The discovery document stays when `HASS_ENABLE` is switched off, and the topics when `MQTT_TOPIC` changes | `README.md` |
| A stored evcc record is believed: the bridge cannot tell that the user set the same mode while it was stopped | `docs/evcc.md` |
| Unknown keys in `config.yaml` are ignored without a word | this page |
| `/api/health` stays 200 while the inverter or the broker is away: a restart would bring neither back | `changelog.md` |
| A battery mode that cannot be stored is carried out all the same and only logged | `docs/evcc.md` |
| `online` keeps its last value when the bridge stops; `connected` 0 makes the entities unavailable | this page |

## Slices

The topic letters are those of the method's catalogue: A upgrade, B backup and
restore, C interrupted and refused writes, D start and stop, E lost
dependencies, F long runs, G locks and callbacks, H load, I notice and repair,
J delivery, L MQTT bridges. go-keba2mqtt and go-daikin2mqtt use the same
numbers.

| # | Slice (event, process) | Files | Catalogue topics | Last audit |
| --- | --- | --- | --- | --- |
| 1 | Upgrade, downgrade or restore, with the files, options and retained topics of the older version | `internal/config/`, `internal/hass/`, `internal/registers/`, `registers.yaml`, `internal/coordinator/evcc_store.go`, `script/`, `addon/`, `Dockerfile` | A, B, J, L | 2027-01-01, 5acb4b7 |
| 2 | The broker or Home Assistant goes and comes back, at start or while running | `cmd/mtec2mqtt/main.go`, `internal/coordinator/` | E, I, L | 2027-01-01, 5acb4b7 |
| 3 | The inverter goes and comes back, at start or while running, with commands in between | `internal/coordinator/`, `internal/modbus/` | E, H, I | 2027-01-01, 5acb4b7 |
| 4 | The bridge starts, stops, crashes or cannot write | `cmd/mtec2mqtt/main.go`, `internal/coordinator/evcc.go`, `internal/coordinator/evcc_store.go`, `internal/diag/`, `script/`, `addon/` | C, D, I, J | 2027-01-01, 5acb4b7 |
| 5 | Months of running, with many commands and callbacks that wait | `internal/coordinator/`, `internal/state/`, `internal/web/` | F, G, H | 2027-01-01, 5acb4b7 |
