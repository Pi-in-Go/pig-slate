<h1 align="center">pig-slate</h1>

<p align="center">
  Go port of pi-slate as a fused PiG Piglet with 63 themes and a split-sidebar workbench.
</p>

<p align="center">
  <a href="https://github.com/Pi-in-Go/pig-slate/actions/workflows/ci.yml"><img src="https://github.com/Pi-in-Go/pig-slate/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <img src="https://img.shields.io/badge/Go-1.26+-00ADD8" alt="Go: 1.26+">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-blue" alt="License: MIT"></a>
  <br>
  <a href="https://github.com/GaganSD/coding-agent-toolkit"><img src="https://img.shields.io/badge/Upstream-pi--slate%20v0.4.3-8A2BE2" alt="Upstream: pi-slate v0.4.3"></a>
  <a href="https://pi-in-go.dev"><img src="https://img.shields.io/badge/PiG-pi--in--go.dev-25c99b" alt="PiG: pi-in-go.dev"></a>
</p>

---

`pig-slate` ports [pi-slate](https://github.com/GaganSD/coding-agent-toolkit) (`v0.4.3`, MIT, by Gagan Devagiri) to [PiG](https://github.com/MichaelKinsy/PiG) as a single fused Go binary with all 63 Slate themes, a split-sidebar terminal workbench, and native [Tern](https://stencil.so/tern) surface support.

## Build and run

Requires Go 1.26+ and a matching `pig` binary.

```sh
mkdir -p dist/staged/piglets/pig-slate/packages
cp -R piglets/pig-slate/. dist/staged/piglets/pig-slate/
cp -R components/pi-slate dist/staged/piglets/pig-slate/packages/pi-slate
sed 's|local:\.\./\.\./components/pi-slate|local:./packages/pi-slate|g' \
  piglets/pig-slate/piglet.yaml > dist/staged/piglets/pig-slate/piglet.yaml

pig piglet validate dist/staged/piglets/pig-slate/piglet.yaml
pig piglet build dist/staged/piglets/pig-slate/piglet.yaml --format binary --out ./pig-slate
./pig-slate
```

## What is included

| Path | Role |
| --- | --- |
| `components/pi-slate` | Go extension (`pi-slate.json` settings, `/slate`, `/theme`, `/prompts`, `/shortcuts`, `/logo`, `/exit`, progress animations, diff/tool cards) and 63 Slate theme files |
| `piglets/pig-slate` | Piglet manifest, split-sidebar terminal + Tern frontend (`frontend/`), `PARITY.md`, and `proof/` inventory |

## Tern and opt-outs

Inside a direct [Tern](https://stencil.so/tern) pane (`TERM_PROGRAM=tern`, no multiplexer), `pig-slate` renders natively through the Tern Surface Protocol and falls back to its ANSI workbench outside Tern.

- `PIG_TUI_NATIVE=0` or `TERN_TSP=0`: disable native Tern drawing and use the ANSI workbench.
- `PIG_SLATE_STOCK_TUI=1`: fall back to PiG's stock TUI while keeping the `pi-slate` extension active.

## Test

```sh
go -C components/pi-slate/extensions/pi-slate test -count=1 ./...
go -C piglets/pig-slate/frontend test -count=1 ./...
```

## Upstream and license

Unofficial Go port of [GaganSD/coding-agent-toolkit](https://github.com/GaganSD/coding-agent-toolkit) (`pi-slate` `v0.4.3`). Licensed under [MIT](LICENSE); see [`components/pi-slate/CREDITS.md`](components/pi-slate/CREDITS.md) and [`components/pi-slate/provenance.json`](components/pi-slate/provenance.json).
