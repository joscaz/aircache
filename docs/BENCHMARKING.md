# Benchmarking DXMT Shader Caches with `aircache`

This guide defines a repeatable 3-run methodology to measure the exact impact of `aircache` on macOS (Apple Silicon + DXMT) without conflating DXMT's SQLite AIR cache with Apple's driver-level Metal pipeline cache.

## Two Compilation Stages to Separate

When a DirectX 10/11 game runs on macOS via DXMT, shader compilation happens in two distinct stages:

1. **Stage 1 — DXBC → Metal AIR (`aircache` scope):** DXMT translates Windows DXBC bytecode into Apple Metal AIR bitcode (`MTLB`, `air64-apple-macosx*`) and stores it in `DXMT_SHADER_CACHE_PATH/shaders_<ver>.db`. Importing a pre-warmed cache with `aircache` eliminates Stage 1 compilation.
2. **Stage 2 — Metal AIR → GPU Machine Code (Apple driver scope):** macOS compiles Metal AIR into GPU-specific `MTLRenderPipelineState` / `MTLComputePipelineState` binaries inside Apple's system Metal shader cache (outside `DXMT_SHADER_CACHE_PATH`).

Because Stage 2 still runs on the first launch after a macOS update or driver cache flush, benchmarking requires three isolated runs to measure each stage separately.

## The 3-Run Methodology

Use the exact same deterministic scene or built-in benchmark (fixed resolution, graphics preset, and duration) for all three runs. Keep `DXMT_SHADER_CACHE_PATH` isolated per run.

### Run 1: Cold Baseline (Stage 1 + Stage 2)

1. Point `DXMT_SHADER_CACHE_PATH` to a fresh, empty directory:
   ```bash
   mkdir -p /tmp/bench-cold
   aircache bench snapshot --label cold-before --cache-dir /tmp/bench-cold --out cold-before.json
   ```
2. Launch the game/benchmark with `DXMT_SHADER_CACHE_PATH=/tmp/bench-cold` (and optionally capture Wine logs + Metal HUD frame times).
3. Snapshot the post-run state and capture the resulting database into `aircache`:
   ```bash
   aircache bench snapshot \
     --label cold-after \
     --cache-dir /tmp/bench-cold \
     --log /tmp/bench-cold/wine.log \
     --frametimes /tmp/bench-cold/frametimes.csv \
     --out cold-after.json

   aircache capture --game my-game /tmp/bench-cold/shaders_320.db
   ```

### Run 2: Imported `aircache` (Stage 1 Skipped)

1. Apply the captured cache to a brand-new, isolated directory:
   ```bash
   mkdir -p /tmp/bench-imported
   aircache apply --target /tmp/bench-imported my-game
   aircache bench snapshot --label imported-before --cache-dir /tmp/bench-imported --out imported-before.json
   ```
2. Run the exact same benchmark scene with `DXMT_SHADER_CACHE_PATH=/tmp/bench-imported`.
   *(To isolate Stage 1 from Stage 2 strictly, clear Apple's Metal cache or run in a fresh user session before Run 2; otherwise note that Apple's Stage 2 cache was already warmed by Run 1.)*
3. Snapshot after exit and verify 100% cache hits:
   ```bash
   aircache bench snapshot \
     --label imported-after \
     --cache-dir /tmp/bench-imported \
     --log /tmp/bench-imported/wine.log \
     --frametimes /tmp/bench-imported/frametimes.csv \
     --out imported-after.json

   aircache bench compare imported-before.json imported-after.json
   ```

### Run 3: Warm Local (Stage 1 + Stage 2 Both Warm)

1. Re-run the exact same benchmark immediately using `/tmp/bench-imported` (now that both DXMT's SQLite cache and Apple's driver pipeline cache are warm):
   ```bash
   aircache bench snapshot \
     --label warm-after \
     --cache-dir /tmp/bench-imported \
     --log /tmp/bench-imported/wine.log \
     --frametimes /tmp/bench-imported/frametimes.csv \
     --out warm-after.json
   ```

## Comparing Runs

Generate Markdown tables (or JSON with `--json`) for pull requests and benchmark reports:

```bash
# Verify imported cache produced zero new shaders, zero WAL writes, and zero lock errors
aircache bench compare imported-before.json imported-after.json

# Compare cold run frame times vs. imported aircache run
aircache bench compare cold-after.json imported-after.json

# Compare imported aircache run vs. warm local run (isolates Stage 2 driver overhead)
aircache bench compare imported-after.json warm-after.json
```

### What `Cache Hit Verified: YES` Proves

`aircache bench compare` marks `cache_hit_verified: true` only when all five conditions hold:

- A DXMT SQLite database existed in the baseline snapshot (`db_path` non-empty)
- `new_shaders_compiled == 0`
- `wal_bytes_written == 0`
- `cache_writer_lock_errors == 0` (zero `[CacheWriter] Failed to insert: database is locked` lines)
- The database `sha256` digest is byte-for-byte unchanged

## Recorded Results

### Unigine Heaven 4.0 (DX11, High, 1728×1117 Windowed)

- **Hardware / OS:** Apple M5 Pro (24 GB), macOS 26.4.1 (`25E253`)
- **Stack:** Sikarugir (`wine sikarugir 11.0`), DXMT `v0.80-244-g7c8dee1` (`shaders_320.db` / `cache_26`, `air64-apple-macosx15.0.0`)
- **Scope note:** This baseline pass verified Stage 1 shader compilation, WAL writes, lock errors, and DB digests (Stage 2 Metal driver cache under `$TMPDIR/../C/org.winehq.wine/com.apple.metal` was wiped before Run 1 and Run 2). Frame-time CSV / FPS cards were not recorded in this pass and remain to be measured in a follow-up benchmark.

| Run | Stage 1 (DXMT AIR) | Stage 2 (Metal Driver) | Shaders Compiled | DB Size Delta | WAL Written | Lock Errors |
|---|---|---|---:|---:|---:|---:|
| 1. Cold | Empty | Wiped | +153 (`0 → 153`) | +1,232,896 B | 0 B | 0 |
| 2. Imported (`aircache`) | Pre-seeded (`153`) | Wiped | +0 (`153 → 153`) | +0 B | 0 B | 0 |
| 3. Warm Local | Warm (`153`) | Warm | +0 (`153 → 153`) | +0 B | 0 B | 0 |
