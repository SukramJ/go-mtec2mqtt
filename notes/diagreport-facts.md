# Diagnostic reports — the signals (fact note)

Wave 6 of go-bridgeui `docs/concept-v1-diagnoseberichte.md`. What this
bridge can see when something fails, read from its own code (2026-12-19,
main `2499d2e`) and from go-modbus v0.4.0; every code in
`internal/diag/catalog.go` rests on one row here. Line numbers are those
of the branch `feat/diagreport`.

## Operations and their signals

| Operation | Where | Signal | Code |
| --- | --- | --- | --- |
| config load | `loadConfig` (`cmd/mtec2mqtt/main.go:603`) | `*config.ValidationError` with one issue each, or the YAML error | `config-invalid` |
| broker TLS | `cfg.MQTTTLSConfig` (`main.go:164`) | go-mqtt `ErrInvalidCAFile`, file errors | `mqtt-tls` (step `mqtt-tls`) |
| register catalogue | `loadCatalog` (`main.go:632`) | no `registers.yaml` found, or not readable (`fs.ErrNotExist`/`ErrPermission`): wrapped in `diag.ErrCatalogMissing` (new); any other error is the loader's (unknown type, bad key) | `register-catalog-missing`, `register-catalog-invalid` |
| broker | `startMQTT` (`main.go:528`) | retries until the context ends; the first failure ends the start report (new `failed` hook), the retry goes on | `mqtt-*` (shared) |
| Modbus connect | `connectModbus` (`internal/coordinator/coordinator.go:866`) → go-modbus `Connect` | a dial error (`*net.OpError`, `os.ErrDeadlineExceeded` from `dialError`, go-modbus `client.go:252`); retried with backoff 1 s → 30 s | step `connect`: every network failure is `modbus-unreachable` |
| STATIC read | `waitForStatic` / `tryInitFromStatic` (`coordinator.go:884`, `:920`) | the reader's joined cluster errors (`internal/modbus/reader.go:64`); a read without a usable serial is wrapped in `diag.ErrIdentity` (new, `:932`, `:939`); retried every 10 s | by the error (below), `inverter-identity-missing` |
| transaction | go-modbus `do` / `failLocked` (`client.go:440`, `:527`) | `*protocol.ExceptionError` (0x02 apart), `ErrUnitMismatch` (`:509`), `ErrTIDMismatch`, `os.ErrDeadlineExceeded` (MODBUS_TIMEOUT), EOF/reset, `ErrNotConnected` after a poisoned socket; a caller's context is reported as that context's error and records nothing | `modbus-exception-illegal-address`, `modbus-exception`, `modbus-unit-mismatch`, `modbus-tid-mismatch`, `modbus-timeout`, `modbus-connection-closed`, `modbus-unreachable` |
| watchdog | `modbusWatchdog` (`coordinator.go:1149`) | reconnects every 5 s while `IsConnected` is false | step `reconnect`: `modbus-unreachable` |
| polls | `publishGroupOnce` (`internal/coordinator/poll.go:115`) | the group's joined errors; partial results are published | one connection report per group and run of failures (`FailAfter 2`: the reader goes on after a failed cluster and the next tick reads again, so one failed cycle — a cluster in the watchdog's reconnect window — is not yet a report) |
| unmapped value | `noteUnmapped` (`poll.go:218`) | `coordinator.unmapped_value`, once per register and raw value | the first one per process cuts a device profile (`poll.go:198`), coverage `unknown`, code `value-unmapped` |
| `set` parse | `onSet` (`coordinator.go:736`) | `coordinator.set_rejected`: a structured payload | `command-value-invalid` (`*diag.Refusal`) |
| write queue | `enqueueWrite` (`coordinator.go:821`) | `coordinator.write_queue_full`: no room after dropping the oldest eight times | `command-queue-full`. Dropping the oldest (`write_queue_full_dropped_oldest`) is the queue's policy, no failure |
| write | `writeWorker` → `dispatchWriteRetrying` (`coordinator.go:1190`, `:1229`) | the reader's `ErrUnknownRegister`, `ErrNotWritable`, `ErrPseudoUnsupported`, `ErrValueParse` (`reader.go:35`–`46`), final; transport errors retried 3× (`isTransientWriteErr`, `:1271`); an exception on FC06 | `command-target-unknown`, `command-value-invalid`, `write-refused`, else the transport's code |
| readback | `readback` (`internal/coordinator/diag.go`) | one FC03 of the register `commandFollow` (3 s) after the failure, through the same client | section "Register after the command" (raw and processed) |

`modbus-tid-mismatch` and `modbus-connection-closed` are additions to the
concept's list: go-modbus reports both distinctly, and both point at the
environment (a second Modbus client) or the device, not at a timeout.

## Unit-id probe (#68)

#68: an Energybutler GEN3 showing unit 247 on its display answered through
its Espressif Modbus-TCP gateway only under unit id 255 and timed out under
247. go-modbus fixes the unit id per client (`Config.UnitID`) and checks
it in every response (`client.go:509`); there is no per-request unit id.

Decision: the probe (`internal/diag/probe.go`) runs **once per process**,
on the first failed STATIC read whose error it can explain (a timeout, a
closed connection, a unit-id mismatch: `diag.WantsProbe`). It runs inside
`waitForStatic`, before the polls, the write worker and the watchdog
exist, so nothing else uses the link; the coordinator **closes the
bridge's own connection first** and reconnects after it. The probe then
tries MODBUS_SLAVE and 247, 252, 255, 1 one after the other, each on its
own short go-modbus client (one connection at a time, 300 ms apart,
timeout `min(MODBUS_TIMEOUT, 3 s)`), reading only the serial-number
register (10000, 8 words, STATIC). The gateway therefore never sees two
clients at once — the code states nothing about how many it accepts, so
the probe does not rely on it. A gateway's exceptions 0x0A/0x0B count as
"no device behind this unit". The result is the finding `unit-id-probe`
(attributes `unit_id_<n>` and `answering`) in the report that the
failure ends: the start report while it is open, else the STATIC
connection report. A finding naming another answering unit turns the
timeout into `modbus-unit-mismatch`.

Not done: a probe while the bridge runs (after a good start, a
`unit-mismatch` mid-run would need the polls stopped); a probe from the
web UI.

Found on the way: after a failed STATIC read that poisoned the socket
(every timeout does), `waitForStatic` retried on a closed connection for
ever (`ErrNotConnected`), because the watchdog starts only after it. It
now reconnects before the next attempt.

## What a report never carries

- `MQTT_PASSWORD`, `WEB_PASSWORD` (`diag.Secrets`, added to the redactor
  once the config is read). The keys `password`, `mqtt_password`,
  `web_password`, `token`, `secret` are masked by key.
- Register values of writes: go-modbus's `Event` carries none
  (`observer.go`), and the traffic (`internal/diag/traffic.go`) keeps
  function, unit id, register range, transaction id, result and duration
  only — not the inverter's address either. A command report carries the
  command's topic and value and the register read back.
- Hashed in the public variant: `MODBUS_IP`, the broker, the account
  names, `DEVICE_NAME` (`diag.Identifiers`) and the inverter's serial
  (`Coordinator.identify`), wherever they appear; addresses and URLs in
  free text by pattern. `TestNoSecretInAnyVariant`,
  `TestStartReportCompletedByStatic` and `TestDeviceProfileCoverage` hold
  them to it.

## Log subject

The coordinator and the Modbus client log through
`logger.With("subject", "inverter")` (`main.go:199`), so a report about the
inverter finds their records (the capture tries `subject` before `serial`,
which `coordinator.static_initialised` also carries).

## Device profile and learn recording

The dashboard's one device is the inverter (`internal/web`, ID = serial,
`inverter` before it is known). The profile lists every Modbus register of
`registers.yaml` with its last polled value: curated (polled, a Home
Assistant entity; or polled without hass hints, published on MQTT only
on purpose — mapping `<group>/<key> (mqtt only)`, owner decision
2026-12-19, so `device-partial` marks real gaps only), skipped (no group:
not polled; or a `hass_component_type` the builder does not emit),
unknown (a value its `hass_value_items` have no label for). No register
is generic: the bridge has no fallback mapping. The
pseudo-registers are the bridge's computations and are left out. The
model is known when the equipment code resolves (`equipmentLookup`).

`Onboarding.Watch` listens to the polls only: no extra request, no
register outside the catalogue, the pacing stays the bridge's; its
resolution is `REFRESH_NOW` for the live groups (the concept's shorter
interval during a recording is not done).

## Storage and install

`MTEC_DATA_DIR` (the add-on's `script/run.sh` sets `/data`) →
`<dir>/diagreports`, else `$XDG_STATE_HOME/mtec2mqtt` or
`~/.local/state/mtec2mqtt`.

## Not in this wave

`maintenance/set/report` and `diagnostics/last` over MQTT (needs a
go-hamqtt hook, as in the other bridges); the go-hamqtt discovery hooks
(`discovery` kind); `mtec-util report`.
