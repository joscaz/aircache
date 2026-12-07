package bench

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/joscaz/aircache/internal/dxmt"
)

const cacheWriterLockPattern = "[CacheWriter] Failed to insert: database is locked"

// SnapshotOptions configures how a benchmark snapshot is collected.
type SnapshotOptions struct {
	Label          string
	CacheDir       string
	LogPath        string
	FrameTimesPath string
}

// FrameStats summarizes frame-time latency and stutter counts in milliseconds.
type FrameStats struct {
	SampleCount       int     `json:"sample_count"`
	AvgMs             float64 `json:"avg_ms"`
	P95Ms             float64 `json:"p95_ms"`
	P99Ms             float64 `json:"p99_ms"`
	MaxMs             float64 `json:"max_ms"`
	StuttersOver50ms  int     `json:"stutters_over_50ms"`
	StuttersOver100ms int     `json:"stutters_over_100ms"`
}

// Snapshot captures the state of a DXMT shader cache directory and optional telemetry logs.
type Snapshot struct {
	Timestamp             time.Time   `json:"timestamp"`
	Label                 string      `json:"label"`
	CacheDir              string      `json:"cache_dir"`
	DBPath                string      `json:"db_path,omitempty"`
	TableName             string      `json:"table_name,omitempty"`
	ShaderCount           int         `json:"shader_count"`
	DBSizeBytes           int64       `json:"db_size_bytes"`
	WALSizeBytes          int64       `json:"wal_size_bytes"`
	SHA256                string      `json:"sha256,omitempty"`
	CacheWriterLockErrors int         `json:"cache_writer_lock_errors"`
	FrameStats            *FrameStats `json:"frame_stats,omitempty"`
}

// FrameStatsDelta holds candidate minus baseline frame-time deltas.
type FrameStatsDelta struct {
	AvgMsDelta             float64 `json:"avg_ms_delta"`
	P95MsDelta             float64 `json:"p95_ms_delta"`
	P99MsDelta             float64 `json:"p99_ms_delta"`
	MaxMsDelta             float64 `json:"max_ms_delta"`
	StuttersOver50msDelta  int     `json:"stutters_over_50ms_delta"`
	StuttersOver100msDelta int     `json:"stutters_over_100ms_delta"`
}

// DiffReport compares a baseline Snapshot against a candidate Snapshot.
type DiffReport struct {
	Baseline           Snapshot         `json:"baseline"`
	Candidate          Snapshot         `json:"candidate"`
	NewShadersCompiled int              `json:"new_shaders_compiled"`
	DBSizeDeltaBytes   int64            `json:"db_size_delta_bytes"`
	WALBytesWritten    int64            `json:"wal_bytes_written"`
	LockErrorDelta     int              `json:"lock_error_delta"`
	SHA256Unchanged    bool             `json:"sha256_unchanged"`
	CacheHitVerified   bool             `json:"cache_hit_verified"`
	FrameDelta         *FrameStatsDelta `json:"frame_delta,omitempty"`
}

// CaptureSnapshot inspects cacheDir (and optional Wine/DXMT and frame-time logs) and returns a Snapshot.
func CaptureSnapshot(ctx context.Context, opts SnapshotOptions) (Snapshot, error) {
	if strings.TrimSpace(opts.Label) == "" {
		return Snapshot{}, errors.New("snapshot label is required")
	}
	if strings.TrimSpace(opts.CacheDir) == "" {
		return Snapshot{}, errors.New("cache directory is required")
	}

	info, err := os.Stat(opts.CacheDir)
	if err != nil {
		return Snapshot{}, fmt.Errorf("stat cache dir %s: %w", opts.CacheDir, err)
	}
	if !info.IsDir() {
		return Snapshot{}, fmt.Errorf("cache path %s is not a directory", opts.CacheDir)
	}

	snap := Snapshot{
		Timestamp: time.Now().UTC(),
		Label:     opts.Label,
		CacheDir:  opts.CacheDir,
	}

	dbPath, err := findCacheDB(opts.CacheDir)
	if err != nil {
		return Snapshot{}, err
	}
	if dbPath != "" {
		// Stat the WAL file before opening SQLite so closing the connection cannot checkpoint or remove it first.
		if walInfo, err := os.Stat(dbPath + "-wal"); err == nil && !walInfo.IsDir() {
			snap.WALSizeBytes = walInfo.Size()
		} else if err != nil && !os.IsNotExist(err) {
			return Snapshot{}, fmt.Errorf("stat wal file: %w", err)
		}

		rep, err := dxmt.Inspect(ctx, dbPath)
		if err != nil {
			return Snapshot{}, fmt.Errorf("inspect cache db %s: %w", dbPath, err)
		}
		snap.DBPath = dbPath
		snap.TableName = rep.TableName
		snap.ShaderCount = rep.ShaderCount
		snap.DBSizeBytes = rep.SizeBytes
		snap.SHA256 = rep.SHA256
	}

	if opts.LogPath != "" {
		lockErrs, err := CountLockErrors(opts.LogPath)
		if err != nil {
			return Snapshot{}, err
		}
		snap.CacheWriterLockErrors = lockErrs
	}

	if opts.FrameTimesPath != "" {
		samples, err := ParseFrameTimesFile(opts.FrameTimesPath)
		if err != nil {
			return Snapshot{}, err
		}
		stats, err := SummarizeFrameTimes(samples)
		if err != nil {
			return Snapshot{}, err
		}
		snap.FrameStats = &stats
	}

	return snap, nil
}

// Compare computes the delta report between a baseline snapshot and a candidate snapshot.
func Compare(baseline, candidate Snapshot) DiffReport {
	newShaders := candidate.ShaderCount - baseline.ShaderCount
	dbSizeDelta := candidate.DBSizeBytes - baseline.DBSizeBytes
	walWritten := candidate.WALSizeBytes - baseline.WALSizeBytes
	lockDelta := candidate.CacheWriterLockErrors - baseline.CacheWriterLockErrors
	shaUnchanged := baseline.SHA256 != "" && baseline.SHA256 == candidate.SHA256

	cacheHitVerified := baseline.DBPath != "" &&
		shaUnchanged &&
		newShaders == 0 &&
		walWritten == 0 &&
		candidate.CacheWriterLockErrors == 0

	report := DiffReport{
		Baseline:           baseline,
		Candidate:          candidate,
		NewShadersCompiled: newShaders,
		DBSizeDeltaBytes:   dbSizeDelta,
		WALBytesWritten:    walWritten,
		LockErrorDelta:     lockDelta,
		SHA256Unchanged:    shaUnchanged,
		CacheHitVerified:   cacheHitVerified,
	}

	if baseline.FrameStats != nil && candidate.FrameStats != nil {
		report.FrameDelta = &FrameStatsDelta{
			AvgMsDelta:             round2(candidate.FrameStats.AvgMs - baseline.FrameStats.AvgMs),
			P95MsDelta:             round2(candidate.FrameStats.P95Ms - baseline.FrameStats.P95Ms),
			P99MsDelta:             round2(candidate.FrameStats.P99Ms - baseline.FrameStats.P99Ms),
			MaxMsDelta:             round2(candidate.FrameStats.MaxMs - baseline.FrameStats.MaxMs),
			StuttersOver50msDelta:  candidate.FrameStats.StuttersOver50ms - baseline.FrameStats.StuttersOver50ms,
			StuttersOver100msDelta: candidate.FrameStats.StuttersOver100ms - baseline.FrameStats.StuttersOver100ms,
		}
	}

	return report
}

// CountLockErrors counts DXMT SQLite CacheWriter lock failure lines in a Wine/DXMT log file.
func CountLockErrors(logPath string) (int, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return 0, fmt.Errorf("open log %s: %w", logPath, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	count := 0
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), cacheWriterLockPattern) {
			count++
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("scan log %s: %w", logPath, err)
	}
	return count, nil
}

var (
	reMsValue  = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)\s*ms\b`)
	reFPSLabel = regexp.MustCompile(`(?i)\bfps\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)`)
	reFPSSuf   = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)\s*fps\b`)
)

// ParseFrameTimesFile reads frame times (in milliseconds) from a newline-delimited, CSV, or Metal HUD log file.
func ParseFrameTimesFile(path string) ([]float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open frametimes %s: %w", path, err)
	}
	defer f.Close()

	var (
		samples     []float64
		csvColIdx   = -1
		csvIsFPS    bool
		headerCheck bool
	)

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Handle CSV lines (comma-separated).
		if strings.Contains(line, ",") {
			fields := strings.Split(line, ",")
			if !headerCheck {
				headerCheck = true
				if col, isFPS, ok := detectCSVHeader(fields); ok {
					csvColIdx = col
					csvIsFPS = isFPS
					continue
				}
			}

			val, ok := parseCSVLine(fields, csvColIdx, csvIsFPS)
			if ok && val > 0 {
				samples = append(samples, val)
			}
			continue
		}

		// Plain numeric line (assumed milliseconds).
		if v, err := strconv.ParseFloat(line, 64); err == nil {
			if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				samples = append(samples, v)
			}
			continue
		}

		// Textual frame-time or Metal HUD FPS lines (e.g. "frametime: 16.67 ms" or "FPS: 60.0").
		if m := reMsValue.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > 0 {
				samples = append(samples, v)
			}
			continue
		}
		if m := reFPSLabel.FindStringSubmatch(line); len(m) == 2 {
			if fps, err := strconv.ParseFloat(m[1], 64); err == nil && fps > 0 {
				samples = append(samples, 1000.0/fps)
			}
			continue
		}
		if m := reFPSSuf.FindStringSubmatch(line); len(m) == 2 {
			if fps, err := strconv.ParseFloat(m[1], 64); err == nil && fps > 0 {
				samples = append(samples, 1000.0/fps)
			}
			continue
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan frametimes %s: %w", path, err)
	}
	if len(samples) == 0 {
		return nil, fmt.Errorf("no valid frame-time samples found in %s", path)
	}
	return samples, nil
}

// SummarizeFrameTimes computes average, P95, P99, max, and stutter counts from millisecond frame times.
func SummarizeFrameTimes(samples []float64) (FrameStats, error) {
	if len(samples) == 0 {
		return FrameStats{}, errors.New("at least one frame-time sample is required")
	}

	sorted := make([]float64, len(samples))
	copy(sorted, samples)
	sort.Float64s(sorted)

	var (
		sum         float64
		stutters50  int
		stutters100 int
	)
	for _, ms := range sorted {
		sum += ms
		if ms > 50.0 {
			stutters50++
		}
		if ms > 100.0 {
			stutters100++
		}
	}

	return FrameStats{
		SampleCount:       len(sorted),
		AvgMs:             round2(sum / float64(len(sorted))),
		P95Ms:             round2(percentile(sorted, 0.95)),
		P99Ms:             round2(percentile(sorted, 0.99)),
		MaxMs:             round2(sorted[len(sorted)-1]),
		StuttersOver50ms:  stutters50,
		StuttersOver100ms: stutters100,
	}, nil
}

// SaveSnapshot writes a Snapshot as indented JSON to path.
func SaveSnapshot(path string, snap Snapshot) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal snapshot: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write snapshot %s: %w", path, err)
	}
	return nil
}

// LoadSnapshot reads a JSON Snapshot from path.
func LoadSnapshot(path string) (Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read snapshot %s: %w", path, err)
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return Snapshot{}, fmt.Errorf("parse snapshot %s: %w", path, err)
	}
	if snap.Label == "" {
		return Snapshot{}, fmt.Errorf("snapshot %s missing label", path)
	}
	return snap, nil
}

// FormatJSON renders a DiffReport as indented JSON.
func FormatJSON(report DiffReport) ([]byte, error) {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal diff report: %w", err)
	}
	return append(data, '\n'), nil
}

// FormatMarkdown renders a DiffReport as a GitHub-flavored Markdown comparison table.
func FormatMarkdown(report DiffReport) string {
	var b strings.Builder

	fmt.Fprintf(&b, "## Benchmark Comparison: `%s` vs. `%s`\n\n", report.Baseline.Label, report.Candidate.Label)
	if report.CacheHitVerified {
		b.WriteString("**Cache Hit Verified:** YES (0 new shaders compiled, 0 WAL bytes written, 0 lock errors, SHA-256 unchanged)\n\n")
	} else {
		b.WriteString("**Cache Hit Verified:** NO\n\n")
	}

	b.WriteString("| Metric | Baseline | Candidate | Delta |\n")
	b.WriteString("|---|---:|---:|---:|\n")
	fmt.Fprintf(&b, "| Shaders Compiled | %d | %d | %+d |\n",
		report.Baseline.ShaderCount, report.Candidate.ShaderCount, report.NewShadersCompiled)
	fmt.Fprintf(&b, "| DB Size (bytes) | %d | %d | %+d |\n",
		report.Baseline.DBSizeBytes, report.Candidate.DBSizeBytes, report.DBSizeDeltaBytes)
	fmt.Fprintf(&b, "| WAL Size (bytes) | %d | %d | %+d |\n",
		report.Baseline.WALSizeBytes, report.Candidate.WALSizeBytes, report.WALBytesWritten)
	fmt.Fprintf(&b, "| CacheWriter Lock Errors | %d | %d | %+d |\n",
		report.Baseline.CacheWriterLockErrors, report.Candidate.CacheWriterLockErrors, report.LockErrorDelta)
	fmt.Fprintf(&b, "| SHA-256 | `%s` | `%s` | %s |\n",
		shortHash(report.Baseline.SHA256), shortHash(report.Candidate.SHA256), shaStatus(report.SHA256Unchanged))

	if report.FrameDelta != nil && report.Baseline.FrameStats != nil && report.Candidate.FrameStats != nil {
		bf := report.Baseline.FrameStats
		cf := report.Candidate.FrameStats
		fd := report.FrameDelta

		b.WriteString("\n### Frame-Time Summary\n\n")
		b.WriteString("| Metric | Baseline | Candidate | Delta |\n")
		b.WriteString("|---|---:|---:|---:|\n")
		fmt.Fprintf(&b, "| Samples | %d | %d | %+d |\n",
			bf.SampleCount, cf.SampleCount, cf.SampleCount-bf.SampleCount)
		fmt.Fprintf(&b, "| Avg (ms) | %.2f | %.2f | %+.2f |\n",
			bf.AvgMs, cf.AvgMs, fd.AvgMsDelta)
		fmt.Fprintf(&b, "| P95 (ms) | %.2f | %.2f | %+.2f |\n",
			bf.P95Ms, cf.P95Ms, fd.P95MsDelta)
		fmt.Fprintf(&b, "| P99 (ms) | %.2f | %.2f | %+.2f |\n",
			bf.P99Ms, cf.P99Ms, fd.P99MsDelta)
		fmt.Fprintf(&b, "| Max (ms) | %.2f | %.2f | %+.2f |\n",
			bf.MaxMs, cf.MaxMs, fd.MaxMsDelta)
		fmt.Fprintf(&b, "| Stutters > 50 ms | %d | %d | %+d |\n",
			bf.StuttersOver50ms, cf.StuttersOver50ms, fd.StuttersOver50msDelta)
		fmt.Fprintf(&b, "| Stutters > 100 ms | %d | %d | %+d |\n",
			bf.StuttersOver100ms, cf.StuttersOver100ms, fd.StuttersOver100msDelta)
	}

	return b.String()
}

func findCacheDB(cacheDir string) (string, error) {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return "", fmt.Errorf("read cache dir %s: %w", cacheDir, err)
	}

	var allDBs []string
	var shaderDBs []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".db") {
			full := filepath.Join(cacheDir, name)
			allDBs = append(allDBs, full)
			if strings.HasPrefix(name, "shaders_") {
				shaderDBs = append(shaderDBs, full)
			}
		}
	}

	if len(allDBs) == 0 {
		return "", nil
	}
	if len(allDBs) == 1 {
		return allDBs[0], nil
	}
	if len(shaderDBs) == 1 {
		return shaderDBs[0], nil
	}
	sort.Strings(allDBs)
	return "", fmt.Errorf("multiple .db files found in %s: %v", cacheDir, allDBs)
}

func detectCSVHeader(fields []string) (colIdx int, isFPS bool, isHeader bool) {
	for i, raw := range fields {
		h := strings.ToLower(strings.TrimSpace(raw))
		if strings.Contains(h, "frametime") || strings.Contains(h, "frame_time") || strings.HasSuffix(h, "_ms") || h == "ms" {
			return i, false, true
		}
		if h == "fps" || strings.HasSuffix(h, "_fps") {
			return i, true, true
		}
	}
	// If the first field is non-numeric, treat as header even if unrecognized.
	if _, err := strconv.ParseFloat(strings.TrimSpace(fields[0]), 64); err != nil {
		return -1, false, true
	}
	return -1, false, false
}

func parseCSVLine(fields []string, colIdx int, isFPS bool) (float64, bool) {
	if colIdx >= 0 && colIdx < len(fields) {
		v, err := strconv.ParseFloat(strings.TrimSpace(fields[colIdx]), 64)
		if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		if isFPS {
			return 1000.0 / v, true
		}
		return v, true
	}

	// Without a recognized header, prefer the second column when two numeric columns exist (e.g. "frame,ms"),
	// otherwise fall back to the first numeric column.
	if len(fields) >= 2 {
		if v, err := strconv.ParseFloat(strings.TrimSpace(fields[1]), 64); err == nil && v > 0 {
			return v, true
		}
	}
	if len(fields) >= 1 {
		if v, err := strconv.ParseFloat(strings.TrimSpace(fields[0]), 64); err == nil && v > 0 {
			return v, true
		}
	}
	return 0, false
}

func percentile(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func shortHash(h string) string {
	if h == "" {
		return "(none)"
	}
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func shaStatus(unchanged bool) string {
	if unchanged {
		return "unchanged"
	}
	return "changed"
}
