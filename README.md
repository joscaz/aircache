# aircache

Content-addressed Metal AIR shader cache manager for Windows DX10/DX11 games running on macOS via **DXMT**.

DXMT translates DirectX 10/11 shaders (DXBC) into Apple Metal AIR bitcode (`MTLB`, `air64-apple-macosx*`) and stores them in SQLite (`shaders_<ver>.db` → `cache_<ver>(key BLOB PRIMARY KEY, value BLOB NOT NULL)`). `aircache` makes those caches inspectable, verifiable, safely mergeable, and reusable across clean installs.

## Quick Start

Requires **Go 1.26+** (pure Go via `modernc.org/sqlite`, zero CGO).

```bash
go build -o aircache ./cmd/aircache

# 1. Auto-detect Sikarugir, CrossOver, and Heroic bottles + DXMT caches
./aircache detect

# 2. Capture and vacuum a DXMT cache into the immutable local store
./aircache capture --game unigine-heaven /path/to/shaders_320.db

# 3. Apply a stored cache to a detected bottle (or any --target directory)
./aircache apply --bottle SpikaA unigine-heaven

# 4. Push or pull against a static HTTP(S) or local directory registry
./aircache push --registry https://cache.example.com unigine-heaven
./aircache pull --registry https://cache.example.com --bottle SpikaA unigine-heaven
```

> **Note:** Applying a cache places `shaders_*.db` into the target (or bottle's suggested) cache directory. Make sure your launcher/wrapper runs the game with `DXMT_SHADER_CACHE_PATH` set to that directory.

## Commands

| Command | Purpose |
|---|---|
| `aircache detect [--json]` | Discover Sikarugir, CrossOver, and Heroic bottles, DXMT versions, and `shaders_*.db` files. |
| `aircache inspect [--json] <db>` | Validate every shader entry (`40`-byte key + `MTLB` header), list Metal AIR targets, and print SHA-256. |
| `aircache capture --game <id> <db>` | Validate, vacuum, export in SQLite WAL mode, and store immutably under `<store>/store/<sha256>/`. |
| `aircache merge --game <id> <db1> <db2>...` | Deterministically merge multiple caches; fails on conflicting values for the same key or mismatched AIR targets. |
| `aircache apply (--target <dir> \| --bottle <name>) <game-or-hash>` | Atomically install a stored cache into `DXMT_SHADER_CACHE_PATH` and clear stale `-wal`/`-shm`/`-lock` sidecars. |
| `aircache pull --registry <url-or-dir> [--target <dir> \| --bottle <name>] <game-or-hash>` | Download a cache from a static HTTP(S) or local directory registry, verify SHA-256 + every `MTLB` row, store it, and optionally apply it. |
| `aircache push --registry <url-or-dir> <game-or-hash>` | Verify local digest integrity, upload the content-addressed blob, and update the registry `index.json`. |
| `aircache list` | List all stored games, shader counts, AIR targets, and short hashes. |
| `aircache bench snapshot --label <name> --cache-dir <dir> [--log <wine.log>] [--frametimes <file>] [--out <file.json>]` | Capture a before/after benchmark snapshot (shader count, DB/WAL sizes, `CacheWriter` lock errors, optional frame-time stats). |
| `aircache bench compare [--json] <baseline.json> <candidate.json>` | Diff two snapshots and verify whether an imported cache achieved a 100% cache hit. |

### Configuration & Environment Variables

- `--store <dir>` / `AIRCACHE_HOME` — overrides the local store root (default `~/.local/share/aircache`) for `capture`, `merge`, `apply`, `pull`, `push`, and `list`.
- `--registry <url-or-dir>` / `AIRCACHE_REGISTRY` — default HTTP(S) URL or local directory for `pull` and `push`.
- `--token <secret>` / `AIRCACHE_TOKEN` — optional Bearer token sent on HTTP `pull` and `push` requests.

## Storage & Safety Guarantees

- **Strict validation:** Every shader row must have a 40-byte key and `MTLB` Metal library header. Pulled caches are verified against their manifest SHA-256 and rebuilt cleanly via `dxmt.ExportClean`.
- **No silent merge conflicts:** `merge` rejects identical keys with differing `MTLB` bytes (`ErrConflictingShader`) and mismatched Metal AIR targets (`ErrIncompatibleAIRTarget`).
- **Deterministic WAL exports:** Clean exports are sorted by key, vacuumed, and switched to SQLite `WAL` journal mode with no leftover sidecars—matching DXMT's runtime mode so imported DBs remain byte-for-byte unchanged on a 100% hit.
- **Immutable local store:**
  - `<store>/store/<sha256>/<db_name>` (`0444` read-only)
  - `<store>/store/<sha256>/manifest.json` (`0444` read-only)
  - `<store>/games/<game_id>` → atomic symlink to `../store/<sha256>`

## Current Status & Benchmarks

| Area | Status |
|---|---|
| Same-machine clean transplant (M5 Pro, macOS 26.4.1, DXMT `v0.80`) | **Verified** — 153/153 shaders loaded with 0 new shaders compiled and 0 B WAL written ([results](docs/BENCHMARKING.md#recorded-results)). |
| Cross-SoC portability (e.g., M1 → M5) | **Not yet verified** — AIR bitcode is hardware-agnostic in format, but cross-chip testing is still pending. |
| Frame-time / stutter reduction vs. Stage 2 Metal driver cache | **Not yet measured** — `aircache` skips Stage 1 (DXBC → Metal AIR), not Apple's downstream `MTLRenderPipelineState` driver cache. |

See [docs/BENCHMARKING.md](docs/BENCHMARKING.md) for the 3-run methodology (**Cold** vs. **Imported** vs. **Warm Local**) and recorded results.
