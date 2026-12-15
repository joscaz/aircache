# aircache

Content-addressed Metal AIR shader cache manager for Windows DX10/DX11 games running on macOS via **DXMT**.

## Why

DXMT translates DirectX 10/11 shaders (DXBC) into Apple Metal AIR bitcode (`MTLB`, `air64-apple-macosx*`) and caches them in a SQLite database (`shaders_<ver>.db` → `cache_<ver>(key BLOB PRIMARY KEY, value BLOB NOT NULL)`).

`aircache` makes those DXMT caches inspectable, verifiable, mergeable, and reusable across clean installs:

- **Validated:** Enforces 40-byte keys, `MTLB` Metal library magic headers, matching `cache_<ver>` tables, and matching Metal AIR targets.
- **Safe merging:** Rejects conflicting `(key → value)` pairs instead of silently overwriting or discarding differences.
- **Immutable local store:** Stores vacuumed, deterministic SQLite caches by SHA-256 with atomic game pointers.

## Current Status & Scope

- **Verified:** Clean transplant of a captured `shaders_320.db` into an isolated `DXMT_SHADER_CACHE_PATH` on the same Apple Silicon machine (M5 Pro, macOS 26.4.1, DXMT v0.80) produces 100% cache hits with zero WAL writes.
- **Not yet verified:** Cross-SoC portability (e.g., M1 → M5) and quantitative frame-time spike benchmarks comparing cold start vs. imported AIR cache vs. warm Metal pipeline state cache. Note that DXMT's SQLite cache stores translated Metal AIR bitcode (skipping DXBC → AIR compilation), not Apple's downstream `MTLRenderPipelineState` driver cache.

## Usage

```bash
go build -o aircache ./cmd/aircache

# Inspect a DXMT shader cache and validate every MTLB entry
./aircache inspect /path/to/shaders_320.db

# Capture and vacuum a cache into the immutable local store (~/.local/share/aircache)
./aircache capture --game unigine-heaven /path/to/shaders_320.db

# Safely merge caches (fails on conflicting values or mismatched AIR targets)
./aircache merge --game unigine-heaven run1/shaders_320.db run2/shaders_320.db

# Auto-detect Sikarugir, CrossOver, and Heroic bottles
./aircache detect

# Atomically apply a pre-warmed cache into a game's DXMT_SHADER_CACHE_PATH or detected bottle
./aircache apply --target /path/to/game/cache unigine-heaven
./aircache apply --bottle SpikaA unigine-heaven

# Push/pull against a static HTTP(S) or local directory binary cache (R2, S3, GitHub Pages, etc.)
./aircache push --registry https://cache.example.com unigine-heaven
./aircache pull --registry https://cache.example.com --bottle SpikaA unigine-heaven

# List stored game caches
./aircache list
```
