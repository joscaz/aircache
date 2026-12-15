package dxmt

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/joscaz/aircache/internal/domain"
	_ "modernc.org/sqlite"
)

func seedTestDB(t *testing.T, path, table string, rows []domain.ShaderEntry) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()

	if _, err := db.Exec("CREATE TABLE " + table + " (key BLOB PRIMARY KEY, value BLOB NOT NULL);"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	for _, r := range rows {
		if _, err := db.Exec("INSERT INTO "+table+" (key, value) VALUES (?, ?);", r.Key, r.Value); err != nil {
			t.Fatalf("insert row: %v", err)
		}
	}
}

func makeShader(seed byte) domain.ShaderEntry {
	key := bytes.Repeat([]byte{seed}, domain.ExpectedKeyLen)
	val := append([]byte("MTLB\x01\x00air64-apple-macosx15.0.0\x00"), seed)
	return domain.ShaderEntry{Key: key, Value: val}
}

func TestInspectAndMerge(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	db1 := filepath.Join(tmp, "p1", "shaders_320.db")
	db2 := filepath.Join(tmp, "p2", "shaders_320.db")
	out := filepath.Join(tmp, "merged", "shaders_320.db")

	if err := writeTestFileDir(db1); err != nil {
		t.Fatal(err)
	}
	if err := writeTestFileDir(db2); err != nil {
		t.Fatal(err)
	}

	s1 := makeShader(0x01)
	s2 := makeShader(0x02)
	s3 := makeShader(0x03)

	seedTestDB(t, db1, "cache_26", []domain.ShaderEntry{s1, s2})
	seedTestDB(t, db2, "cache_26", []domain.ShaderEntry{s2, s3})

	rep, err := Inspect(ctx, db1)
	if err != nil {
		t.Fatalf("Inspect() error = %v", err)
	}
	if rep.TableName != "cache_26" || rep.ShaderCount != 2 || rep.InvalidCount != 0 {
		t.Fatalf("unexpected inspect report: %+v", rep)
	}

	merged, err := Merge(ctx, []string{db1, db2}, out)
	if err != nil {
		t.Fatalf("Merge() error = %v", err)
	}
	if merged.ShaderCount != 3 {
		t.Fatalf("merged ShaderCount = %d, want 3", merged.ShaderCount)
	}
	if merged.DuplicatesSkip != 1 {
		t.Fatalf("merged DuplicatesSkip = %d, want 1", merged.DuplicatesSkip)
	}
	if merged.AIRTarget != "air64-apple-macosx15.0.0" {
		t.Fatalf("merged AIRTarget = %q, want air64-apple-macosx15.0.0", merged.AIRTarget)
	}

	// Deterministic output check: merging in reverse order produces the exact same SHA-256.
	outRev := filepath.Join(tmp, "merged_rev", "shaders_320.db")
	mergedRev, err := Merge(ctx, []string{db2, db1}, outRev)
	if err != nil {
		t.Fatalf("Merge(reverse) error = %v", err)
	}
	if mergedRev.SHA256 != merged.SHA256 {
		t.Fatalf("non-deterministic merge hash: forward=%s reverse=%s", merged.SHA256, mergedRev.SHA256)
	}

	// Verify exported DB uses WAL header bytes (0x02, 0x02 at offsets 18-19) with no leftover sidecars.
	header, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read exported db: %v", err)
	}
	if len(header) < 20 || header[18] != 2 || header[19] != 2 {
		t.Fatalf("expected SQLite WAL header bytes [2, 2], got [%d, %d]", header[18], header[19])
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(out + suffix); !os.IsNotExist(err) {
			t.Fatalf("expected no leftover %s sidecar after clean export", suffix)
		}
	}
}

func TestMergeRejectsCorruptedShader(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	badDB := filepath.Join(tmp, "shaders_320.db")
	outDB := filepath.Join(tmp, "out.db")

	seedTestDB(t, badDB, "cache_26", []domain.ShaderEntry{
		{Key: bytes.Repeat([]byte{0x01}, domain.ExpectedKeyLen), Value: []byte("POISON")},
	})

	if _, err := Merge(ctx, []string{badDB}, outDB); err == nil {
		t.Fatal("expected error for non-MTLB shader, got nil")
	}
}

func TestMergeRejectsConflictsAndMismatchedTargets(t *testing.T) {
	ctx := context.Background()
	keyA := bytes.Repeat([]byte{0x0A}, domain.ExpectedKeyLen)
	keyB := bytes.Repeat([]byte{0x0B}, domain.ExpectedKeyLen)

	tests := []struct {
		name    string
		rows1   []domain.ShaderEntry
		rows2   []domain.ShaderEntry
		wantErr error
	}{
		{
			name: "rejects conflicting value for identical key",
			rows1: []domain.ShaderEntry{
				{Key: keyA, Value: []byte("MTLB\x01air64-apple-macosx15.0.0\x00aaa")},
			},
			rows2: []domain.ShaderEntry{
				{Key: keyA, Value: []byte("MTLB\x01air64-apple-macosx15.0.0\x00bbb")},
			},
			wantErr: domain.ErrConflictingShader,
		},
		{
			name: "rejects incompatible Metal AIR targets",
			rows1: []domain.ShaderEntry{
				{Key: keyA, Value: []byte("MTLB\x01air64-apple-macosx15.0.0\x00aaa")},
			},
			rows2: []domain.ShaderEntry{
				{Key: keyB, Value: []byte("MTLB\x01air64-apple-macosx26.0.0\x00bbb")},
			},
			wantErr: domain.ErrIncompatibleAIRTarget,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			db1 := filepath.Join(tmp, "db1", "shaders_320.db")
			db2 := filepath.Join(tmp, "db2", "shaders_320.db")
			out := filepath.Join(tmp, "out", "shaders_320.db")
			if err := writeTestFileDir(db1); err != nil {
				t.Fatal(err)
			}
			if err := writeTestFileDir(db2); err != nil {
				t.Fatal(err)
			}
			seedTestDB(t, db1, "cache_26", tt.rows1)
			seedTestDB(t, db2, "cache_26", tt.rows2)

			_, err := Merge(ctx, []string{db1, db2}, out)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Merge() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestOpenReadOnlyDoesNotCreateMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does_not_exist.db")
	if _, err := Inspect(context.Background(), missing); err == nil {
		t.Fatal("expected error inspecting missing file, got nil")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("Inspect created missing file %s", missing)
	}
}

func writeTestFileDir(path string) error {
	return os.MkdirAll(filepath.Dir(path), 0o755)
}
