# Security audit profile

What a security audit of this bridge starts from. It is the input of the
owner's `security-audit` method, which several repositories share and which is
kept outside this one. The page describes structure, assumptions and decisions.
It never names an open finding. Report a vulnerability privately to the owner,
not in an issue.

go-mtec2mqtt polls an M-TEC Energybutler inverter over Modbus, publishes its
values over MQTT and writes commands back.

## What is worth protecting

1. **Control of the inverter and the battery**: operating mode, charge and
   discharge limits, grid injection.
2. **Credentials** of the MQTT broker and the web page.
3. **Personal data**: serial number, consumption over the day.
4. **Availability.**

## Attackers

| Attacker | Has | In scope |
| --- | --- | --- |
| Device on the LAN | reaches the web page where it is bound to the network; may answer as the inverter | yes, the reference attacker |
| Client on the MQTT broker | may publish below the topic root | yes, for what goes beyond the documented commands |
| Web page in the operator's browser | cross-site requests, DNS rebinding, framing | yes |
| Reader of a published report | the public form | yes |
| Other add-on or container on the host | the hassio network | yes |
| Local user on the host | configuration and data directory | yes for permissions |
| Operator | configuration | no |

## Entry points

| Entry point | Default | Protection | Code |
| --- | --- | --- | --- |
| `<name>/set/...` | on | the broker's access control; writable registers only | `internal/coordinator/`, `internal/registers/` |
| evcc commands | opt-in | the same | `internal/evcc/` |
| Maintenance topics | on | the broker's access control | go-hamqtt `publisher` |
| Modbus answers | on | frame checks of go-modbus, decoding by the catalogue | `internal/modbus/`, `internal/coordinator/process.go` |
| Register catalogue `registers.yaml` | on, read at start | validation | `internal/registers/load.go` |
| Stored battery mode `evcc-batterymode-<serial>.json` in `MTEC_DATA_DIR` | read at start | readable by the bridge's user only; version, serial and values checked | `internal/coordinator/evcc_store.go` |
| Web page and its API, reports included | standalone off and bound to loopback; add-on on, Ingress only until a password is set | go-bridgeui: Basic auth, Host, peer and same-origin checks | `internal/web/web.go` |
| Configuration file, environment, add-on options | on | validation | `internal/config/`, `script/run.sh` |
| Installer, run as root through a pipe | on demand | checksum of the release | `script/install.sh` |

## Outbound connections

| To | Trust | Code |
| --- | --- | --- |
| Inverter, Modbus | none by protocol | `internal/modbus/` |
| MQTT broker | plain by default | `internal/config/` |

## Expected from libraries

| Module | Expectation |
| --- | --- |
| go-modbus | an answer never panics and never exceeds one frame; a mismatch closes the connection |
| go-bridgeui | no route answers without the password when one is set; a foreign page cannot trigger a write; no registered secret in a report |
| go-hamqtt, go-mqtt | retained commands are not executed; packet sizes are limited |

## Checks that already run

| Check | Covers | Does not cover |
| --- | --- | --- |
| gosec through golangci-lint, CodeQL (Go), govulncheck, go-licenses | data flow in Go, advisories | shell scripts |
| Fuzz tests | none in this repository | command payloads, decoding |

## Accepted by decision

| Decision | Where it is recorded |
| --- | --- |
| Whoever may publish on the broker can use the commands and the maintenance topics | `config-template.yaml` |
| Without credentials the page is open to every permitted peer, writes included | go-bridgeui's audit profile |
| Failed logins are not throttled, plain HTTP | go-bridgeui's audit profile |

## Slices

Topic letters are those of the method's catalogue: A authentication, C
browsers, D network position, E parsers, F injection, G files, H outbound
requests, I secrets, J concurrency, K supply chain, L MQTT bridges.

| # | Slice | Files | Topics | Last audit |
| --- | --- | --- | --- | --- |
| 1 | Commands, polling, inverter | `internal/coordinator/`, `internal/modbus/`, `internal/registers/`, `internal/evcc/`, `internal/hass/`, `internal/state/`, `cmd/` | E, F, J, L | 2026-12-30, `76a3b2c` |
| 2 | Web page, reports, configuration | `internal/web/`, `internal/diag/`, `internal/config/`, `cmd/mtec2mqtt/` | A, C, F, G, I | 2026-12-30, `76a3b2c` |
| 3 | Delivery | `.github/`, `script/`, `addon/`, `Dockerfile`, `Makefile` | K | 2026-12-30, `76a3b2c` |
