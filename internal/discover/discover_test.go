package discover

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestScannerScanEmptyHome(t *testing.T) {
	home := t.TempDir()
	scanner := NewScanner(home)

	bottles, err := scanner.Scan()
	if err != nil {
		t.Fatalf("Scan() unexpected error: %v", err)
	}
	if len(bottles) != 0 {
		t.Fatalf("Scan() got %d bottles, want 0", len(bottles))
	}

	loose, err := scanner.ScanLooseCaches()
	if err != nil {
		t.Fatalf("ScanLooseCaches() unexpected error: %v", err)
	}
	if len(loose) != 0 {
		t.Fatalf("ScanLooseCaches() got %d files, want 0", len(loose))
	}
}

func TestScannerScanLaunchers(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, home string)
		want  func(home string) []Bottle
	}{
		{
			name: "sikarugir wrappers with and without dxmt version",
			setup: func(t *testing.T, home string) {
				// Valid wrapper with DXMT version and local shader cache.
				spika := filepath.Join(home, "Applications", "Sikarugir", "SpikaA.app", "Contents", "SharedSupport")
				mustMkdirAll(t, filepath.Join(spika, "prefix", "drive_c"))
				mustWriteFile(t, filepath.Join(spika, "renderer", "dxmt", "version"), "v0.80-244-g7c8dee1\n")
				mustWriteFile(t, filepath.Join(spika, "dxmt-cache", "shaders_320.db"), "db")
				mustWriteFile(t, filepath.Join(spika, "dxmt-cache", "shaders_320.db-wal"), "wal")

				// Valid wrapper without DXMT version file.
				alpha := filepath.Join(home, "Applications", "Sikarugir", "Alpha.app", "Contents", "SharedSupport")
				mustMkdirAll(t, filepath.Join(alpha, "prefix"))

				// Invalid entries that should be ignored.
				mustMkdirAll(t, filepath.Join(home, "Applications", "Sikarugir", "Broken.app", "Contents"))
				mustMkdirAll(t, filepath.Join(home, "Applications", "Sikarugir", "NotAnApp", "Contents", "SharedSupport", "prefix"))
			},
			want: func(home string) []Bottle {
				alphaRoot := filepath.Join(home, "Applications", "Sikarugir", "Alpha.app")
				spikaRoot := filepath.Join(home, "Applications", "Sikarugir", "SpikaA.app")
				return []Bottle{
					{
						Name:              "Alpha",
						Launcher:          LauncherSikarugir,
						RootPath:          alphaRoot,
						PrefixPath:        filepath.Join(alphaRoot, "Contents", "SharedSupport", "prefix"),
						SuggestedCacheDir: filepath.Join(alphaRoot, "Contents", "SharedSupport", "dxmt-cache"),
					},
					{
						Name:              "SpikaA",
						Launcher:          LauncherSikarugir,
						RootPath:          spikaRoot,
						PrefixPath:        filepath.Join(spikaRoot, "Contents", "SharedSupport", "prefix"),
						DXMTVersion:       "v0.80-244-g7c8dee1",
						CacheFiles:        []string{filepath.Join(spikaRoot, "Contents", "SharedSupport", "dxmt-cache", "shaders_320.db")},
						SuggestedCacheDir: filepath.Join(spikaRoot, "Contents", "SharedSupport", "dxmt-cache"),
					},
				}
			},
		},
		{
			name: "crossover bottles with drive_c, cxbottle.conf, and AppData cache",
			setup: func(t *testing.T, home string) {
				bottlesDir := filepath.Join(home, "Library", "Application Support", "CrossOver", "Bottles")

				// Full bottle with AppData/Local shader cache.
				steam := filepath.Join(bottlesDir, "Steam")
				mustMkdirAll(t, filepath.Join(steam, "drive_c", "users", "crossover", "AppData", "Local", "dxmt"))
				mustWriteFile(t, filepath.Join(steam, "cxbottle.conf"), "[Bottle]\n")
				mustWriteFile(t, filepath.Join(steam, "drive_c", "users", "crossover", "AppData", "Local", "dxmt", "shaders_320.db"), "db")

				// Bottle identified via cxbottle.conf only.
				confOnly := filepath.Join(bottlesDir, "BattleNet")
				mustWriteFile(t, filepath.Join(confOnly, "cxbottle.conf"), "[Bottle]\n")

				// Ignored directories.
				mustMkdirAll(t, filepath.Join(bottlesDir, ".hidden", "drive_c"))
				mustMkdirAll(t, filepath.Join(bottlesDir, "EmptyDir"))
			},
			want: func(home string) []Bottle {
				bottlesDir := filepath.Join(home, "Library", "Application Support", "CrossOver", "Bottles")
				bnet := filepath.Join(bottlesDir, "BattleNet")
				steam := filepath.Join(bottlesDir, "Steam")
				return []Bottle{
					{
						Name:              "BattleNet",
						Launcher:          LauncherCrossOver,
						RootPath:          bnet,
						PrefixPath:        bnet,
						SuggestedCacheDir: filepath.Join(bnet, "dxmt-cache"),
					},
					{
						Name:              "Steam",
						Launcher:          LauncherCrossOver,
						RootPath:          steam,
						PrefixPath:        steam,
						CacheFiles:        []string{filepath.Join(steam, "drive_c", "users", "crossover", "AppData", "Local", "dxmt", "shaders_320.db")},
						SuggestedCacheDir: filepath.Join(steam, "dxmt-cache"),
					},
				}
			},
		},
		{
			name: "heroic prefixes and GamesConfig deduplication",
			setup: func(t *testing.T, home string) {
				prefixesDir := filepath.Join(home, "Games", "Heroic", "Prefixes")
				cfgDir := filepath.Join(home, "Library", "Application Support", "heroic", "GamesConfig")

				// Direct drive_c prefix.
				witcher := filepath.Join(prefixesDir, "Witcher3")
				mustMkdirAll(t, filepath.Join(witcher, "drive_c"))

				// Proton-style pfx/drive_c prefix.
				control := filepath.Join(prefixesDir, "Control")
				mustMkdirAll(t, filepath.Join(control, "pfx", "drive_c"))

				// Custom prefix referenced only via GamesConfig (nested JSON).
				custom := filepath.Join(home, "CustomPrefixes", "Cyberpunk")
				mustMkdirAll(t, filepath.Join(custom, "drive_c"))
				mustWriteFile(t, filepath.Join(cfgDir, "cyberpunk.json"), `{"cyberpunk": {"winePrefix": "`+filepath.ToSlash(custom)+`"}}`)

				// Duplicate GamesConfig pointing to Witcher3 (must not duplicate).
				mustWriteFile(t, filepath.Join(cfgDir, "witcher.json"), `{"winePrefix": "`+filepath.ToSlash(witcher)+`"}`)

				// Malformed JSON should be skipped gracefully.
				mustWriteFile(t, filepath.Join(cfgDir, "broken.json"), `{not valid json`)
			},
			want: func(home string) []Bottle {
				prefixesDir := filepath.Join(home, "Games", "Heroic", "Prefixes")
				control := filepath.Join(prefixesDir, "Control")
				custom := filepath.Join(home, "CustomPrefixes", "Cyberpunk")
				witcher := filepath.Join(prefixesDir, "Witcher3")
				return []Bottle{
					{
						Name:              "Control",
						Launcher:          LauncherHeroic,
						RootPath:          control,
						PrefixPath:        filepath.Join(control, "pfx"),
						SuggestedCacheDir: filepath.Join(control, "dxmt-cache"),
					},
					{
						Name:              "Cyberpunk",
						Launcher:          LauncherHeroic,
						RootPath:          custom,
						PrefixPath:        custom,
						SuggestedCacheDir: filepath.Join(custom, "dxmt-cache"),
					},
					{
						Name:              "Witcher3",
						Launcher:          LauncherHeroic,
						RootPath:          witcher,
						PrefixPath:        witcher,
						SuggestedCacheDir: filepath.Join(witcher, "dxmt-cache"),
					},
				}
			},
		},
		{
			name: "loose and per-bottle Library/Caches/dxmt files",
			setup: func(t *testing.T, home string) {
				spika := filepath.Join(home, "Applications", "Sikarugir", "SpikaA.app", "Contents", "SharedSupport")
				mustMkdirAll(t, filepath.Join(spika, "prefix"))

				steam := filepath.Join(home, "Library", "Application Support", "CrossOver", "Bottles", "Steam")
				mustMkdirAll(t, filepath.Join(steam, "drive_c"))

				dxmtCache := filepath.Join(home, "Library", "Caches", "dxmt")
				mustWriteFile(t, filepath.Join(dxmtCache, "shaders_320.db"), "loose")
				mustWriteFile(t, filepath.Join(dxmtCache, "ignored.txt"), "txt")
				mustWriteFile(t, filepath.Join(dxmtCache, "spikaa", "shaders_330.db"), "spika-only")
			},
			want: func(home string) []Bottle {
				dxmtCache := filepath.Join(home, "Library", "Caches", "dxmt")
				steam := filepath.Join(home, "Library", "Application Support", "CrossOver", "Bottles", "Steam")
				spikaRoot := filepath.Join(home, "Applications", "Sikarugir", "SpikaA.app")
				return []Bottle{
					{
						Name:              "Steam",
						Launcher:          LauncherCrossOver,
						RootPath:          steam,
						PrefixPath:        steam,
						CacheFiles:        []string{filepath.Join(dxmtCache, "shaders_320.db")},
						SuggestedCacheDir: filepath.Join(steam, "dxmt-cache"),
					},
					{
						Name:       "SpikaA",
						Launcher:   LauncherSikarugir,
						RootPath:   spikaRoot,
						PrefixPath: filepath.Join(spikaRoot, "Contents", "SharedSupport", "prefix"),
						CacheFiles: []string{
							filepath.Join(dxmtCache, "shaders_320.db"),
							filepath.Join(dxmtCache, "spikaa", "shaders_330.db"),
						},
						SuggestedCacheDir: filepath.Join(spikaRoot, "Contents", "SharedSupport", "dxmt-cache"),
					},
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			tt.setup(t, home)

			scanner := NewScanner(home)
			got, err := scanner.Scan()
			if err != nil {
				t.Fatalf("Scan() unexpected error: %v", err)
			}

			want := tt.want(home)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Scan() mismatch:\ngot:  %#v\nwant: %#v", got, want)
			}
		})
	}
}

func TestScannerFindByName(t *testing.T) {
	home := t.TempDir()

	// Unique Sikarugir bottle.
	spika := filepath.Join(home, "Applications", "Sikarugir", "SpikaA.app", "Contents", "SharedSupport")
	mustMkdirAll(t, filepath.Join(spika, "prefix"))

	// Ambiguous bottle name across CrossOver and Heroic.
	mustMkdirAll(t, filepath.Join(home, "Library", "Application Support", "CrossOver", "Bottles", "Steam", "drive_c"))
	mustMkdirAll(t, filepath.Join(home, "Games", "Heroic", "Prefixes", "steam", "drive_c"))

	scanner := NewScanner(home)

	tests := []struct {
		name         string
		query        string
		wantName     string
		wantLauncher string
		wantErr      error
	}{
		{
			name:         "exact match",
			query:        "SpikaA",
			wantName:     "SpikaA",
			wantLauncher: LauncherSikarugir,
		},
		{
			name:         "case-insensitive match",
			query:        "spikaa",
			wantName:     "SpikaA",
			wantLauncher: LauncherSikarugir,
		},
		{
			name:    "not found",
			query:   "NonExistent",
			wantErr: ErrBottleNotFound,
		},
		{
			name:    "empty name",
			query:   "   ",
			wantErr: ErrBottleNotFound,
		},
		{
			name:    "ambiguous across launchers",
			query:   "Steam",
			wantErr: ErrAmbiguousBottle,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := scanner.FindByName(tt.query)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("FindByName(%q) error = %v, want %v", tt.query, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("FindByName(%q) unexpected error: %v", tt.query, err)
			}
			if got.Name != tt.wantName || got.Launcher != tt.wantLauncher {
				t.Fatalf("FindByName(%q) = (%q, %q), want (%q, %q)", tt.query, got.Name, got.Launcher, tt.wantName, tt.wantLauncher)
			}
		})
	}
}

func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", dir, err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}
