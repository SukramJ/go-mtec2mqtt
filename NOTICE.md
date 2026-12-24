# Notice: works and licences

This repository distributes two works under two licences: the **program**
(MIT, [`LICENSE`](./LICENSE)) and the **register catalogue** `registers.yaml`
(LGPL-3.0-or-later, [`LICENSE.registers`](./LICENSE.registers)).

The project goes back to Christian Rödel's
[`croedel/MTECmqtt`](https://github.com/croedel/MTECmqtt), by way of
[`SukramJ/aiomtec2mqtt`](https://github.com/SukramJ/aiomtec2mqtt). Christian
Rödel reverse-engineered the inverter's Modbus interface and wrote the register
catalogue this project uses. Thank you!

## Works with portions in this tree

### MTECmqtt — LGPL-3.0-or-later

MTECmqtt, Copyright 2024 Christian Rödel, LGPL-3.0-or-later
([text](LICENSE.registers), and the
[text of the GPL version 3](LICENSE.registers.GPL-3.0) it refers to).

- Source: <https://github.com/croedel/MTECmqtt>, `src/mtecmqtt/registers.yaml`,
  read at `71cdde40732e`.
- Portions: `registers.yaml` — the selection of the registers, their order,
  addresses, lengths, units and scales, and the English display names. The
  golden files `internal/hass/testdata/*.json` and
  `internal/coordinator/testdata/topics.json` are written by the tests from it
  and carry its names and keys.

Compared entry by entry with the source:

| | |
| --- | --- |
| Entries of the source that are here | 86 of 86 |
| Display names identical | 86 of 86 |
| Order of the shared entries | identical |
| Length, unit, scale, writable flag, state class of the shared entries | identical |

What this project and aiomtec2mqtt changed or added (Copyright 2026 SukramJ,
under the same licence): eight entries (`10008`, `10112`, `10114`, `52601`,
`52603`, `53509`, `53511`, `53513`), the German display names, the signed type
of the battery temperatures `33003`, `33009` and `33011`, the MQTT key of
`33002`, the snake_case spelling of the groups, and some of the value labels,
templates and Home Assistant component types.

The program reads `registers.yaml` from the filesystem at run time. The file is
not compiled into the binary: the one `go:embed` directive of this repository
(`internal/web/web.go`) covers the web UI's labels under `internal/web/i18n/`.
Another catalogue can be supplied without a rebuild (`--registers`).

## Go modules

The binaries are built with the modules of [`go.mod`](./go.mod); no source of
them is in this tree. Their licences are in the modules, and `make licenses`
refuses a dependency under a reciprocal or forbidden licence.

| Module | Licence |
| --- | --- |
| `github.com/SukramJ/go-bridgeui` | MIT |
| `sukramj.dev/go-ha-catalog` | MIT, its data tables Apache-2.0 |
| `sukramj.dev/go-hamqtt` | MIT |
| `sukramj.dev/go-modbus` | MIT |
| `sukramj.dev/go-mqtt` | MIT |
| `golang.org/x/sync` | BSD-3-Clause |
| `gopkg.in/yaml.v3` | MIT and Apache-2.0 |

## Trademarks

"M-TEC" and product names are trademarks of their respective owners. This
project is not affiliated with or endorsed by any of them.
