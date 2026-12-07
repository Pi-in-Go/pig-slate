# pig-slate

Go port of [`pi-slate`](https://github.com/GaganSD/coding-agent-toolkit) (`v0.4.3`, MIT License, by Gagan Devagiri) packaged as a fused [PiG](https://github.com/MichaelKinsy/PiG) (`v0.9.0`) Piglet with a native D91 split-sidebar workbench frontend.

## What It Ships

- **`components/pi-slate`**: Go extension (`extensions/pi-slate`) and all 63 verbatim Slate theme JSON files (`themes/`), implementing Slate's settings schema (`pi-slate.json`), surfaces, commands (`/slate`, `/theme`, `/prompts`, `/shortcuts`, `/logo`, `/exit`), progress animations (`waves`, `dna-helix`, `snake`, `cylon-scanner`), header, GitHub callouts, split/unified diff cards, and Claude Code tool cards.
- **`piglets/pig-slate`**: Fused PiG Piglet manifest (`piglet.yaml`) and native PiG D91 terminal frontend (`frontend/`) with a live split-pane session sidebar (`CONTEXT` bar, `CACHE` hit share, token totals, turns/cost), transcript windowing, consecutive collapsed tool-card grouping, per-block thought labels, and UI-only turn completion receipts. Set `PIG_SLATE_STOCK_TUI=1` to fall back to PiG's stock ANSI renderer while keeping the `pi-slate` extension active.

## Tern

When run directly inside a [Tern](https://stencil.so/tern) pane (`TERM_PROGRAM=tern` with no multiplexer such as `TMUX`, `STY`, `ZELLIJ`, or `HERDR_ENV`), `pig-slate` draws natively through the Tern Surface Protocol (TSP) via `github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend`. Outside Tern, or if Tern does not answer the protocol hello (or closes the surface mid-run), `pig-slate` falls back seamlessly to its ANSI workbench frontend via `ternfe.Or`.

### What Is Native

- **Brand & welcome**: `pig-slate` surface title and branded `card` (`slate.welcome`) welcome header.
- **Tool cards**: `edit`/`write` as `tool` + native `diff` with `+N -N` stats; `bash` as `tool` with command target, timeout/duration meta, and `code` output; `read` as `tool` with `path:start-end` target and line count; `grep` as `tool` with pattern target; `ls`/`find` as native `tree` on success; `codemode` as `tool` + `code`; `recall` as `tool` + `md`.
- **Session sidebar**: right-hand docked `overlay` (`slate.sidebar`) at `cols >= 100` carrying `kv` session/model/thinking/workspace info, `meter` context bar (`CONTEXT`), and `stats` tokens/cache/cost tiles.
- **Structured transcript & controls**: native `toast`, `col` (`pig.assistant`), and inline `card` (`pig.form`) nodes; native `editor` with caret-anchored `overlay` autocomplete; `spinner` working row with Stop `button`; native `picker`, `prefs`, `status` footer, and overlay sheets.

### Opt-Outs

- `PIG_TUI_NATIVE=0` or `TERN_TSP=0`: disables native Tern drawing and uses `pig-slate`'s ANSI workbench frontend.
- `PIG_SLATE_STOCK_TUI=1`: disables both native Tern drawing and `pig-slate`'s ANSI frontend, falling back to PiG's stock ANSI renderer while keeping the `pi-slate` extension active.

## Build and Run

Requires PiG `v0.9.0` (`pig`) and Go `1.26+`:

```bash
# Stage the local package under the Piglet anchor
mkdir -p dist/staged/piglets/pig-slate/packages
cp -R piglets/pig-slate/. dist/staged/piglets/pig-slate/
cp -R components/pi-slate dist/staged/piglets/pig-slate/packages/pi-slate
sed 's|local:\.\./\.\./components/pi-slate|local:./packages/pi-slate|g' \
  piglets/pig-slate/piglet.yaml > dist/staged/piglets/pig-slate/piglet.yaml

# Validate the staged Piglet manifest
pig piglet validate dist/staged/piglets/pig-slate/piglet.yaml

# Build a fused Piglet binary for your host platform
pig piglet build dist/staged/piglets/pig-slate/piglet.yaml --format binary --out ./pig-slate

# Run it
./pig-slate
```

## Development and Verification

```bash
# Run Go unit tests (with a local PiG v0.9.0 SDK checkout via go.work replace)
go -C components/pi-slate/extensions/pi-slate vet ./...
go -C components/pi-slate/extensions/pi-slate test -count=1 -race ./...
go -C piglets/pig-slate/frontend vet ./...
GOOS=windows go -C piglets/pig-slate/frontend vet ./...
go -C piglets/pig-slate/frontend test -count=1 -race ./...
```

## License and Attribution

- This repository is licensed under the [MIT License](LICENSE).
- Upstream attribution and third-party license notices are in `components/pi-slate/CREDITS.md`, `components/pi-slate/LICENSE`, `components/pi-slate/provenance.json`, and `piglets/pig-slate/provenance.json`.
