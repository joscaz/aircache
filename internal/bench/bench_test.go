package bench

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joscaz/aircache/internal/domain"
	_ "modernc.org/sqlite"
)

func seedBenchDB(t *testing.T, path, table string, count int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()

	if _, err := db.Exec("CREATE TABLE " + table + " (key BLOB PRIMARY KEY, value BLOB NOT NULL);"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	for i := 0; i < count; i++ {
		key := bytes.Repeat([]byte{byte(i + 1)}, domain.ExpectedKeyLen)
		val := append([]byte("MTLB\x01\x00air64-apple-macosx15.0.0\x00"), byte(i+1))
		if _, err := db.Exec("INSERT INTO "+table+" (key, value) VALUES (?, ?);", key, val); err != nil {
			t.Fatalf("insert row %d: %v", i, err)
		}
	}
}

func TestCaptureSnapshot(t *testing.T) {
	ctx := context.Background()

	t.Run("empty cache directory produces zeroed snapshot", func(t *testing.T) {
		dir := t.TempDir()
		snap, err := CaptureSnapshot(ctx, SnapshotOptions{
			Label:    "pre-cold",
			CacheDir: dir,
		})
		if err != nil {
			t.Fatalf("CaptureSnapshot() error = %v", err)
		}
		if snap.Label != "pre-cold" || snap.DBPath != "" || snap.ShaderCount != 0 || snap.WALSizeBytes != 0 {
			t.Fatalf("unexpected empty snapshot: %+v", snap)
		}
	})

	t.Run("populated cache with WAL, Wine log, and frame times", func(t *testing.T) {
		tmp := t.TempDir()
		cacheDir := filepath.Join(tmp, "cache")
		dbPath := filepath.Join(cacheDir, "shaders_320.db")
		seedBenchDB(t, dbPath, "cache_26", 3)

		walBytes := []byte("wal-data-bytes")
		if err := os.WriteFile(dbPath+"-wal", walBytes, 0o644); err != nil {
			t.Fatalf("write wal: %v", err)
		}

		logPath := filepath.Join(tmp, "wine.log")
		logContent := strings.Join([]string{
			"0024:info:dxmt: init",
			"0024:err:dxmt: [CacheWriter] Failed to insert: database is locked",
			"0024:info:dxmt: shader ready",
			"0024:err:dxmt: [CacheWriter] Failed to insert: database is locked",
		}, "\n")
		if err := os.WriteFile(logPath, []byte(logContent), 0o644); err != nil {
			t.Fatalf("write log: %v", err)
		}

		ftPath := filepath.Join(tmp, "frametimes.csv")
		ftContent := "frame,frametime_ms\n1,16.0\n2,16.5\n3,65.0\n4,120.5\n"
		if err := os.WriteFile(ftPath, []byte(ftContent), 0o644); err != nil {
			t.Fatalf("write frametimes: %v", err)
		}

		snap, err := CaptureSnapshot(ctx, SnapshotOptions{
			Label:          "cold-after",
			CacheDir:       cacheDir,
			LogPath:        logPath,
			FrameTimesPath: ftPath,
		})
		if err != nil {
			t.Fatalf("CaptureSnapshot() error = %v", err)
		}
		if snap.DBPath != dbPath {
			t.Fatalf("DBPath = %q, want %q", snap.DBPath, dbPath)
		}
		if snap.TableName != "cache_26" {
			t.Fatalf("TableName = %q, want cache_26", snap.TableName)
		}
		if snap.ShaderCount != 3 {
			t.Fatalf("ShaderCount = %d, want 3", snap.ShaderCount)
		}
		if snap.WALSizeBytes != int64(len(walBytes)) {
			t.Fatalf("WALSizeBytes = %d, want %d", snap.WALSizeBytes, len(walBytes))
		}
		if snap.SHA256 == "" {
			t.Fatal("expected non-empty SHA256")
		}
		if snap.CacheWriterLockErrors != 2 {
			t.Fatalf("CacheWriterLockErrors = %d, want 2", snap.CacheWriterLockErrors)
		}
		if snap.FrameStats == nil {
			t.Fatal("expected non-nil FrameStats")
		}
		if snap.FrameStats.SampleCount != 4 || snap.FrameStats.StuttersOver50ms != 2 || snap.FrameStats.StuttersOver100ms != 1 {
			t.Fatalf("unexpected FrameStats: %+v", snap.FrameStats)
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		tmp := t.TempDir()
		filePath := filepath.Join(tmp, "not-a-dir")
		if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}

		ambigDir := filepath.Join(tmp, "ambiguous")
		seedBenchDB(t, filepath.Join(ambigDir, "a.db"), "cache_26", 1)
		seedBenchDB(t, filepath.Join(ambigDir, "b.db"), "cache_26", 1)

		tests := []struct {
			name string
			opts SnapshotOptions
		}{
			{name: "missing label", opts: SnapshotOptions{CacheDir: tmp}},
			{name: "missing cache dir", opts: SnapshotOptions{Label: "x"}},
			{name: "non-existent cache dir", opts: SnapshotOptions{Label: "x", CacheDir: filepath.Join(tmp, "missing")}},
			{name: "cache path is file", opts: SnapshotOptions{Label: "x", CacheDir: filePath}},
			{name: "ambiguous multiple db files", opts: SnapshotOptions{Label: "x", CacheDir: ambigDir}},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if _, err := CaptureSnapshot(ctx, tt.opts); err == nil {
					t.Fatalf("expected error for %s, got nil", tt.name)
				}
			})
		}
	})
}

func TestParseFrameTimesFile(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		wantCount int
		wantAvg   float64
		wantMax   float64
		wantS50   int
		wantS100  int
		wantErr   bool
	}{
		{
			name:      "plain newline milliseconds with comments",
			content:   "# frame times\n10.0\n\n20.0\n60.0\n120.0\n",
			wantCount: 4,
			wantAvg:   52.5,
			wantMax:   120.0,
			wantS50:   2,
			wantS100:  1,
		},
		{
			name:      "csv with frametime_ms header",
			content:   "timestamp,frametime_ms,gpu\n0.1,16.5,90\n0.2,33.5,92\n0.3,55.0,95\n",
			wantCount: 3,
			wantAvg:   35.0,
			wantMax:   55.0,
			wantS50:   1,
			wantS100:  0,
		},
		{
			name:      "csv with fps header converted to ms",
			content:   "sample,fps\n1,100\n2,50\n3,10\n",
			wantCount: 3,
			wantAvg:   43.33,
			wantMax:   100.0,
			wantS50:   1,
			wantS100:  0,
		},
		{
			name:      "csv without header uses second numeric column",
			content:   "1,15.0\n2,25.0\n",
			wantCount: 2,
			wantAvg:   20.0,
			wantMax:   25.0,
			wantS50:   0,
			wantS100:  0,
		},
		{
			name:      "metal hud text lines with ms and fps",
			content:   "MetalHUD frametime: 16.0 ms\nFPS: 50.0\n8.0 fps\n",
			wantCount: 3,
			wantAvg:   53.67,
			wantMax:   125.0,
			wantS50:   1,
			wantS100:  1,
		},
		{
			name:    "no valid samples returns error",
			content: "# only comments\nnot-a-number\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ft.log")
			if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
				t.Fatal(err)
			}

			samples, err := ParseFrameTimesFile(path)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseFrameTimesFile() error = %v", err)
			}

			stats, err := SummarizeFrameTimes(samples)
			if err != nil {
				t.Fatalf("SummarizeFrameTimes() error = %v", err)
			}
			if stats.SampleCount != tt.wantCount {
				t.Fatalf("SampleCount = %d, want %d", stats.SampleCount, tt.wantCount)
			}
			if stats.AvgMs != tt.wantAvg {
				t.Fatalf("AvgMs = %.2f, want %.2f", stats.AvgMs, tt.wantAvg)
			}
			if stats.MaxMs != tt.wantMax {
				t.Fatalf("MaxMs = %.2f, want %.2f", stats.MaxMs, tt.wantMax)
			}
			if stats.StuttersOver50ms != tt.wantS50 || stats.StuttersOver100ms != tt.wantS100 {
				t.Fatalf("stutters (>50=%d, >100=%d), want (>50=%d, >100=%d)",
					stats.StuttersOver50ms, stats.StuttersOver100ms, tt.wantS50, tt.wantS100)
			}
		})
	}
}

func TestSummarizeFrameTimesPercentiles(t *testing.T) {
	samples := make([]float64, 100)
	for i := 0; i < 100; i++ {
		samples[i] = float64(i + 1)
	}

	stats, err := SummarizeFrameTimes(samples)
	if err != nil {
		t.Fatalf("SummarizeFrameTimes() error = %v", err)
	}
	if stats.P95Ms != 95.0 {
		t.Fatalf("P95Ms = %.2f, want 95.00", stats.P95Ms)
	}
	if stats.P99Ms != 99.0 {
		t.Fatalf("P99Ms = %.2f, want 99.00", stats.P99Ms)
	}
	if stats.MaxMs != 100.0 {
		t.Fatalf("MaxMs = %.2f, want 100.00", stats.MaxMs)
	}
}

func TestCompare(t *testing.T) {
	baseHash := strings.Repeat("a", 64)
	otherHash := strings.Repeat("b", 64)

	tests := []struct {
		name             string
		baseline         Snapshot
		candidate        Snapshot
		wantNewShaders   int
		wantWALWritten   int64
		wantLockDelta    int
		wantCacheHit     bool
		wantHasFrameDiff bool
	}{
		{
			name: "verified 100% cache hit on imported cache",
			baseline: Snapshot{
				Label:       "imported-before",
				DBPath:      "/tmp/shaders_320.db",
				ShaderCount: 412,
				DBSizeBytes: 102400,
				SHA256:      baseHash,
			},
			candidate: Snapshot{
				Label:       "imported-after",
				DBPath:      "/tmp/shaders_320.db",
				ShaderCount: 412,
				DBSizeBytes: 102400,
				SHA256:      baseHash,
			},
			wantNewShaders: 0,
			wantWALWritten: 0,
			wantLockDelta:  0,
			wantCacheHit:   true,
		},
		{
			name: "cold run compiles new shaders and writes WAL",
			baseline: Snapshot{
				Label: "cold-before",
			},
			candidate: Snapshot{
				Label:                 "cold-after",
				DBPath:                "/tmp/shaders_320.db",
				ShaderCount:           412,
				DBSizeBytes:           102400,
				WALSizeBytes:          4096,
				SHA256:                baseHash,
				CacheWriterLockErrors: 3,
			},
			wantNewShaders: 412,
			wantWALWritten: 4096,
			wantLockDelta:  3,
			wantCacheHit:   false,
		},
		{
			name: "WAL bytes written fails cache hit verification",
			baseline: Snapshot{
				Label:       "before",
				DBPath:      "/tmp/shaders_320.db",
				ShaderCount: 100,
				SHA256:      baseHash,
			},
			candidate: Snapshot{
				Label:        "after",
				DBPath:       "/tmp/shaders_320.db",
				ShaderCount:  100,
				WALSizeBytes: 512,
				SHA256:       baseHash,
			},
			wantNewShaders: 0,
			wantWALWritten: 512,
			wantCacheHit:   false,
		},
		{
			name: "lock errors fail cache hit verification",
			baseline: Snapshot{
				Label:       "before",
				DBPath:      "/tmp/shaders_320.db",
				ShaderCount: 100,
				SHA256:      baseHash,
			},
			candidate: Snapshot{
				Label:                 "after",
				DBPath:                "/tmp/shaders_320.db",
				ShaderCount:           100,
				SHA256:                baseHash,
				CacheWriterLockErrors: 1,
			},
			wantNewShaders: 0,
			wantLockDelta:  1,
			wantCacheHit:   false,
		},
		{
			name: "changed SHA-256 fails cache hit verification",
			baseline: Snapshot{
				Label:       "before",
				DBPath:      "/tmp/shaders_320.db",
				ShaderCount: 100,
				SHA256:      baseHash,
			},
			candidate: Snapshot{
				Label:       "after",
				DBPath:      "/tmp/shaders_320.db",
				ShaderCount: 100,
				SHA256:      otherHash,
			},
			wantNewShaders: 0,
			wantCacheHit:   false,
		},
		{
			name: "computes frame-time deltas when both snapshots have FrameStats",
			baseline: Snapshot{
				Label:       "cold",
				DBPath:      "/tmp/shaders_320.db",
				ShaderCount: 100,
				SHA256:      baseHash,
				FrameStats: &FrameStats{
					SampleCount:       100,
					AvgMs:             22.5,
					P95Ms:             65.0,
					P99Ms:             120.0,
					MaxMs:             180.0,
					StuttersOver50ms:  10,
					StuttersOver100ms: 3,
				},
			},
			candidate: Snapshot{
				Label:       "imported",
				DBPath:      "/tmp/shaders_320.db",
				ShaderCount: 100,
				SHA256:      baseHash,
				FrameStats: &FrameStats{
					SampleCount:       100,
					AvgMs:             17.0,
					P95Ms:             24.0,
					P99Ms:             42.0,
					MaxMs:             58.0,
					StuttersOver50ms:  1,
					StuttersOver100ms: 0,
				},
			},
			wantNewShaders:   0,
			wantCacheHit:     true,
			wantHasFrameDiff: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := Compare(tt.baseline, tt.candidate)
			if report.NewShadersCompiled != tt.wantNewShaders {
				t.Fatalf("NewShadersCompiled = %d, want %d", report.NewShadersCompiled, tt.wantNewShaders)
			}
			if report.WALBytesWritten != tt.wantWALWritten {
				t.Fatalf("WALBytesWritten = %d, want %d", report.WALBytesWritten, tt.wantWALWritten)
			}
			if report.LockErrorDelta != tt.wantLockDelta {
				t.Fatalf("LockErrorDelta = %d, want %d", report.LockErrorDelta, tt.wantLockDelta)
			}
			if report.CacheHitVerified != tt.wantCacheHit {
				t.Fatalf("CacheHitVerified = %v, want %v", report.CacheHitVerified, tt.wantCacheHit)
			}
			if (report.FrameDelta != nil) != tt.wantHasFrameDiff {
				t.Fatalf("FrameDelta present = %v, want %v", report.FrameDelta != nil, tt.wantHasFrameDiff)
			}
			if tt.wantHasFrameDiff {
				if report.FrameDelta.StuttersOver50msDelta != -9 || report.FrameDelta.StuttersOver100msDelta != -3 {
					t.Fatalf("unexpected stutter deltas: %+v", report.FrameDelta)
				}
			}
		})
	}
}

func TestSaveLoadAndFormatters(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "nested", "snap.json")

	orig := Snapshot{
		Label:       "imported-after",
		CacheDir:    "/tmp/cache",
		DBPath:      "/tmp/cache/shaders_320.db",
		TableName:   "cache_26",
		ShaderCount: 42,
		DBSizeBytes: 8192,
		SHA256:      strings.Repeat("f", 64),
		FrameStats: &FrameStats{
			SampleCount:      10,
			AvgMs:            16.67,
			P95Ms:            20.1,
			P99Ms:            25.4,
			MaxMs:            30.0,
			StuttersOver50ms: 0,
		},
	}

	if err := SaveSnapshot(path, orig); err != nil {
		t.Fatalf("SaveSnapshot() error = %v", err)
	}
	loaded, err := LoadSnapshot(path)
	if err != nil {
		t.Fatalf("LoadSnapshot() error = %v", err)
	}
	if loaded.Label != orig.Label || loaded.ShaderCount != orig.ShaderCount || loaded.SHA256 != orig.SHA256 {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", loaded, orig)
	}

	report := Compare(orig, loaded)

	md := FormatMarkdown(report)
	for _, want := range []string{
		"## Benchmark Comparison: `imported-after` vs. `imported-after`",
		"**Cache Hit Verified:** YES",
		"### Frame-Time Summary",
		"| Stutters > 50 ms |",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("FormatMarkdown missing %q:\n%s", want, md)
		}
	}

	rawJSON, err := FormatJSON(report)
	if err != nil {
		t.Fatalf("FormatJSON() error = %v", err)
	}
	var decoded DiffReport
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal FormatJSON output: %v", err)
	}
	if !decoded.CacheHitVerified || decoded.NewShadersCompiled != 0 {
		t.Fatalf("unexpected decoded JSON report: %+v", decoded)
	}
}
