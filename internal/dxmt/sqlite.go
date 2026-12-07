package dxmt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/joscaz/aircache/internal/domain"
	_ "modernc.org/sqlite"
)

// ExportResult holds metadata produced when exporting a clean, vacuumed DXMT shader database.
type ExportResult struct {
	DBName      string
	TableName   string
	AIRTarget   string
	ShaderCount int
	SizeBytes   int64
	SHA256      string
}

// MergeResult holds metadata produced when merging multiple DXMT shader databases.
type MergeResult struct {
	ExportResult
	SourcesProcessed int
	TotalInputRows   int
	DuplicatesSkip   int
}

// Inspect reads a DXMT SQLite shader cache, validates every row, and returns a summary report.
func Inspect(ctx context.Context, dbPath string) (domain.InspectReport, error) {
	info, err := os.Stat(dbPath)
	if err != nil {
		return domain.InspectReport{}, fmt.Errorf("stat %s: %w", dbPath, err)
	}

	fileHash, err := FileSHA256(dbPath)
	if err != nil {
		return domain.InspectReport{}, err
	}

	db, err := openReadOnly(dbPath)
	if err != nil {
		return domain.InspectReport{}, err
	}
	defer db.Close()

	tableName, err := DetectTable(ctx, db)
	if err != nil {
		return domain.InspectReport{}, err
	}

	rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT key, value FROM %s", tableName))
	if err != nil {
		return domain.InspectReport{}, fmt.Errorf("query %s: %w", tableName, err)
	}
	defer rows.Close()

	targetSet := make(map[string]struct{})
	report := domain.InspectReport{
		Path:      dbPath,
		DBName:    filepath.Base(dbPath),
		TableName: tableName,
		SizeBytes: info.Size(),
		SHA256:    fileHash,
	}

	for rows.Next() {
		var entry domain.ShaderEntry
		if err := rows.Scan(&entry.Key, &entry.Value); err != nil {
			return domain.InspectReport{}, fmt.Errorf("scan row: %w", err)
		}
		report.ShaderCount++
		report.TotalBlobSize += int64(len(entry.Value))
		if err := entry.Validate(); err != nil {
			report.InvalidCount++
			continue
		}
		targetSet[domain.ExtractAIRTarget(entry.Value)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return domain.InspectReport{}, fmt.Errorf("iterate rows: %w", err)
	}

	for t := range targetSet {
		report.AIRTargets = append(report.AIRTargets, t)
	}
	sort.Strings(report.AIRTargets)

	return report, nil
}

// ExportClean validates all entries in srcPath and writes a clean, deterministic, vacuumed SQLite DB to dstPath.
func ExportClean(ctx context.Context, srcPath, dstPath string) (ExportResult, error) {
	res, err := Merge(ctx, []string{srcPath}, dstPath)
	if err != nil {
		return ExportResult{}, err
	}
	return res.ExportResult, nil
}

// Merge combines one or more DXMT SQLite caches via conflict-free INSERT OR IGNORE into a clean, vacuumed dstPath.
func Merge(ctx context.Context, srcPaths []string, dstPath string) (MergeResult, error) {
	if len(srcPaths) == 0 {
		return MergeResult{}, errors.New("at least one source database is required")
	}

	var (
		tableName  string
		airTarget  string
		dbName     = filepath.Base(srcPaths[0])
		merged     = make(map[string][]byte)
		totalInput int
	)

	for _, srcPath := range srcPaths {
		db, err := openReadOnly(srcPath)
		if err != nil {
			return MergeResult{}, fmt.Errorf("open %s: %w", srcPath, err)
		}

		tName, err := DetectTable(ctx, db)
		if err != nil {
			db.Close()
			return MergeResult{}, fmt.Errorf("detect table in %s: %w", srcPath, err)
		}
		if tableName == "" {
			tableName = tName
		} else if tableName != tName {
			db.Close()
			return MergeResult{}, fmt.Errorf("incompatible cache tables: %s has %s, expected %s", srcPath, tName, tableName)
		}

		rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT key, value FROM %s", tableName))
		if err != nil {
			db.Close()
			return MergeResult{}, fmt.Errorf("query %s in %s: %w", tableName, srcPath, err)
		}

		for rows.Next() {
			var entry domain.ShaderEntry
			if err := rows.Scan(&entry.Key, &entry.Value); err != nil {
				rows.Close()
				db.Close()
				return MergeResult{}, fmt.Errorf("scan row in %s: %w", srcPath, err)
			}
			if err := entry.Validate(); err != nil {
				rows.Close()
				db.Close()
				return MergeResult{}, fmt.Errorf("invalid shader in %s: %w", srcPath, err)
			}
			totalInput++
			rowTarget := domain.ExtractAIRTarget(entry.Value)
			if airTarget == "" {
				airTarget = rowTarget
			} else if rowTarget != airTarget {
				rows.Close()
				db.Close()
				return MergeResult{}, fmt.Errorf("%w in %s: got %q, expected %q",
					domain.ErrIncompatibleAIRTarget, srcPath, rowTarget, airTarget)
			}

			k := string(entry.Key)
			if existing, exists := merged[k]; exists {
				if !bytes.Equal(existing, entry.Value) {
					rows.Close()
					db.Close()
					return MergeResult{}, fmt.Errorf("%w for key %s in %s",
						domain.ErrConflictingShader, hex.EncodeToString(entry.Key[:8]), srcPath)
				}
			} else {
				valCopy := make([]byte, len(entry.Value))
				copy(valCopy, entry.Value)
				merged[k] = valCopy
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			db.Close()
			return MergeResult{}, fmt.Errorf("iterate %s: %w", srcPath, err)
		}
		rows.Close()
		db.Close()
	}

	if len(merged) == 0 {
		return MergeResult{}, errors.New("no valid shaders found in source databases")
	}

	if err := writeCleanDB(ctx, dstPath, tableName, merged); err != nil {
		return MergeResult{}, err
	}

	info, err := os.Stat(dstPath)
	if err != nil {
		return MergeResult{}, fmt.Errorf("stat exported db: %w", err)
	}
	hash, err := FileSHA256(dstPath)
	if err != nil {
		return MergeResult{}, err
	}

	return MergeResult{
		ExportResult: ExportResult{
			DBName:      dbName,
			TableName:   tableName,
			AIRTarget:   airTarget,
			ShaderCount: len(merged),
			SizeBytes:   info.Size(),
			SHA256:      hash,
		},
		SourcesProcessed: len(srcPaths),
		TotalInputRows:   totalInput,
		DuplicatesSkip:   totalInput - len(merged),
	}, nil
}

// DetectTable locates the DXMT shader table (matching cache_<N>) in an open SQLite database.
func DetectTable(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'cache_%' ORDER BY name")
	if err != nil {
		return "", fmt.Errorf("inspect sqlite_master: %w", err)
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return "", err
		}
		if err := domain.ValidateTableName(name); err == nil {
			tables = append(tables, name)
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(tables) == 0 {
		return "", errors.New("no DXMT cache_<version> table found in database")
	}
	if len(tables) > 1 {
		return "", fmt.Errorf("multiple DXMT cache tables found: %v", tables)
	}
	return tables[0], nil
}

// FileSHA256 returns the lowercase hex SHA-256 digest of a file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s for hash: %w", path, err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func openReadOnly(path string) (*sql.DB, error) {
	// Open in normal mode with read-only pragma so WAL files alongside the DB are still read cleanly.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("sql.Open %s: %w", path, err)
	}
	if _, err := db.Exec("PRAGMA query_only = ON;"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set query_only on %s: %w", path, err)
	}
	return db, nil
}

func writeCleanDB(ctx context.Context, dstPath, tableName string, entries map[string][]byte) error {
	if err := domain.ValidateTableName(tableName); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	_ = os.Remove(dstPath)

	db, err := sql.Open("sqlite", dstPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", dstPath, err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = DELETE; PRAGMA synchronous = FULL;"); err != nil {
		return fmt.Errorf("configure pragmas: %w", err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE TABLE %s (key BLOB PRIMARY KEY, value BLOB NOT NULL);", tableName)); err != nil {
		return fmt.Errorf("create table %s: %w", tableName, err)
	}

	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, fmt.Sprintf("INSERT OR IGNORE INTO %s (key, value) VALUES (?, ?);", tableName))
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("prepare insert: %w", err)
	}

	for _, k := range keys {
		if _, err := stmt.ExecContext(ctx, []byte(k), entries[k]); err != nil {
			stmt.Close()
			_ = tx.Rollback()
			return fmt.Errorf("insert shader: %w", err)
		}
	}
	stmt.Close()

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	if _, err := db.ExecContext(ctx, "VACUUM;"); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	// Match DXMT's runtime journal mode (WAL) so opening an imported DB does not
	// rewrite SQLite header bytes 18-19 from DELETE (0x01) to WAL (0x02).
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL; PRAGMA wal_checkpoint(TRUNCATE);"); err != nil {
		return fmt.Errorf("set wal journal mode: %w", err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close %s: %w", dstPath, err)
	}
	_ = os.Remove(dstPath + "-wal")
	_ = os.Remove(dstPath + "-shm")
	return nil
}
