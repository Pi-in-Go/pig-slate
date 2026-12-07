# pig-slate

Single-binary Go Piglet fusing [`components/pi-slate`](../../components/pi-slate) (Go port of `pi-slate` 0.4.3 + all 63 themes) with a native PiG D91 frontend (`./frontend`) that renders Slate's full workbench layout:

- **Live Split-Pane Session Sidebar** (when width ≥ 100 & rows ≥ 30 and focused mode is off): session identity, model/thinking, 1/8-block `CONTEXT` bar, `CACHE` hit share, token totals, turns/cost, and workspace path.
- **Transcript & Tool Cards**: `messageLength` windowing, consecutive collapsed tool-card grouping, per-block `Thought for Ns` labels, UI-only turn completion receipts (`Worked for Ns • HH:MM`), and theme-tinted split/unified diffs.
- **Bordered Composer**: inscribed project/branch/model/thinking/context labels, animated progress indicator (`waves`, `dna-helix`, `snake`, `cylon-scanner`), `/theme` live preview across 63 themes, `/prompts`, `/shortcuts`, `/logo`, `/slate`, and `/exit`.
- **Escape Hatch**: set `PIG_SLATE_STOCK_TUI=1` to use PiG's stock ANSI renderer while keeping the fused `pi-slate` extension active.

## Tern

When launched directly in a Tern pane (`TERM_PROGRAM=tern`, outside `TMUX`/`STY`/`ZELLIJ`/`HERDR_ENV`), `pig-slate` renders natively over the Tern Surface Protocol (TSP):

- **Native elements**: `pig-slate` surface title and `card` (`slate.welcome`) welcome header; per-tool `tool` cards (`edit`/`write` with `diff`, `bash`/`read`/`grep`/`codemode` with `code`, `ls`/`find` with `tree`, `recall` with `md`); right-hand docked `overlay` (`slate.sidebar`) with `kv`, `meter`, and `stats` at `cols >= 100`; structured `toast`, `col` (`pig.assistant`), and `card` (`pig.form`); native `editor`, caret-anchored autocomplete `overlay`, `spinner` working row with Stop `button`, `picker`, `prefs`, and `status` footer.
- **Fallback & opt-outs**: outside Tern, or if Tern stops answering mid-run, `ternfe.Or` hands over to `pig-slate`'s ANSI workbench. Set `PIG_TUI_NATIVE=0` (or `TERN_TSP=0`) to use `pig-slate`'s ANSI workbench inside Tern, or `PIG_SLATE_STOCK_TUI=1` to use PiG's stock ANSI renderer.
