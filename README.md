# aircache

Portable, content-addressed Metal AIR shader cache manager for Windows games running on macOS via **DXMT**.

## Why

Running DirectX 11 games on Apple Silicon via DXMT translates DXBC shaders into Apple Metal AIR bitcode (`MTLB`, `air64-apple-macosx*`) on first encounter, causing heavy shader-compilation stutter and SQLite lock contention.

Because DXMT stores shaders in a pure content-addressed SQLite table (`cache_<ver>(key BLOB PRIMARY KEY, value BLOB NOT NULL)`) with hardware-agnostic Metal AIR bitcode, caches are:

- **Portable across Apple Silicon generations** (M1 → M5) for the same DXMT cache schema.
- **Conflict-free mergeable** across multiple players (`INSERT OR IGNORE`).
- **Verifiable** by enforcing 40-byte keys and `MTLB` Metal library magic headers.

## Usage

```bash
go build -o aircache ./cmd/aircache

# Inspect a DXMT shader cache and validate every MTLB entry
./aircache inspect /path/to/shaders_320.db

# Capture and vacuum a cache into the immutable local store (~/.local/share/aircache)
./aircache capture --game unigine-heaven /path/to/shaders_320.db

# Merge caches from multiple runs or players cleanly
./aircache merge --game unigine-heaven player1/shaders_320.db player2/shaders_320.db

# Atomically apply a pre-warmed cache into a game's DXMT_SHADER_CACHE_PATH
./aircache apply --target /path/to/game/cache unigine-heaven

# List stored game caches
./aircache list
```
