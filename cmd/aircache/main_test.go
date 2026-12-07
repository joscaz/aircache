package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joscaz/aircache/internal/domain"
	"github.com/joscaz/aircache/internal/store"
	_ "modernc.org/sqlite"
)

func TestCmdApplyBottleFlags(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Set up a Sikarugir bottle inside the isolated HOME.
	shared := filepath.Join(home, "Applications", "Sikarugir", "SpikaA.app", "Contents", "SharedSupport")
	if err := os.MkdirAll(filepath.Join(shared, "prefix"), 0o755); err != nil {
		t.Fatalf("mkdir prefix: %v", err)
	}

	// Seed a local store with a dummy cache entry.
	storeRoot := filepath.Join(home, "store-root")
	srcDB := filepath.Join(home, "shaders_320.db")
	if err := os.WriteFile(srcDB, []byte("dummy-sqlite"), 0o644); err != nil {
		t.Fatalf("write dummy db: %v", err)
	}
	st := store.New(storeRoot)
	if _, err := st.Put(srcDB, domain.Manifest{
		GameID:      "heaven",
		DBName:      "shaders_320.db",
		TableName:   "cache_320",
		AIRTarget:   "air64-apple-macosx15.0.0",
		ShaderCount: 1,
		SizeBytes:   12,
		SHA256:      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}); err != nil {
		t.Fatalf("store.Put: %v", err)
	}

	t.Run("mutually exclusive flags rejected", func(t *testing.T) {
		err := run(context.Background(), []string{
			"apply", "--store", storeRoot, "--target", filepath.Join(home, "out"), "--bottle", "SpikaA", "heaven",
		})
		if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
			t.Fatalf("expected mutual exclusion error, got %v", err)
		}
	})

	t.Run("missing both target and bottle rejected", func(t *testing.T) {
		err := run(context.Background(), []string{
			"apply", "--store", storeRoot, "heaven",
		})
		if err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Fatalf("expected usage error, got %v", err)
		}
	})

	t.Run("apply via bottle installs to suggested cache dir", func(t *testing.T) {
		err := run(context.Background(), []string{
			"apply", "--store", storeRoot, "--bottle", "spikaa", "heaven",
		})
		if err != nil {
			t.Fatalf("run apply --bottle: %v", err)
		}
		installed := filepath.Join(shared, "dxmt-cache", "shaders_320.db")
		if _, err := os.Stat(installed); err != nil {
			t.Fatalf("expected installed cache at %s: %v", installed, err)
		}
	})

	t.Run("detect json succeeds", func(t *testing.T) {
		if err := run(context.Background(), []string{"detect", "--json"}); err != nil {
			t.Fatalf("run detect --json: %v", err)
		}
	})
}

func TestBenchCLIWorkflow(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cacheDir := filepath.Join(tmp, "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(cacheDir, "shaders_320.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE cache_26 (key BLOB PRIMARY KEY, value BLOB NOT NULL);"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{0x01}, domain.ExpectedKeyLen)
	val := []byte("MTLB\x01\x00air64-apple-macosx15.0.0\x00x")
	if _, err := db.Exec("INSERT INTO cache_26 (key, value) VALUES (?, ?);", key, val); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	beforeJSON := filepath.Join(tmp, "before.json")
	afterJSON := filepath.Join(tmp, "after.json")

	if err := run(ctx, []string{"bench", "snapshot", "--label", "imported-before", "--cache-dir", cacheDir, "--out", beforeJSON}); err != nil {
		t.Fatalf("bench snapshot before error = %v", err)
	}
	if err := run(ctx, []string{"bench", "snapshot", "--label", "imported-after", "--cache-dir", cacheDir, "--out", afterJSON}); err != nil {
		t.Fatalf("bench snapshot after error = %v", err)
	}
	if err := run(ctx, []string{"bench", "compare", beforeJSON, afterJSON}); err != nil {
		t.Fatalf("bench compare markdown error = %v", err)
	}
	if err := run(ctx, []string{"bench", "compare", "--json", beforeJSON, afterJSON}); err != nil {
		t.Fatalf("bench compare json error = %v", err)
	}
}

func TestPushAndPullCLIWorkflow(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Create a valid DXMT shader DB and capture it into srcStore.
	rawDB := filepath.Join(tmp, "shaders_320.db")
	db, err := sql.Open("sqlite", rawDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE cache_26 (key BLOB PRIMARY KEY, value BLOB NOT NULL);"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{0x07}, domain.ExpectedKeyLen)
	val := []byte("MTLB\x01\x00air64-apple-macosx15.0.0\x00cli")
	if _, err := db.Exec("INSERT INTO cache_26 (key, value) VALUES (?, ?);", key, val); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	srcStore := filepath.Join(tmp, "store-src")
	dstStore := filepath.Join(tmp, "store-dst")
	regDir := filepath.Join(tmp, "registry")
	applyTarget := filepath.Join(tmp, "game-cache")

	if err := run(ctx, []string{"capture", "--store", srcStore, "--game", "unigine-heaven", rawDB}); err != nil {
		t.Fatalf("capture error = %v", err)
	}
	if err := run(ctx, []string{"push", "--store", srcStore, "--registry", regDir, "unigine-heaven"}); err != nil {
		t.Fatalf("push error = %v", err)
	}
	if err := run(ctx, []string{"pull", "--store", dstStore, "--registry", regDir, "--target", applyTarget, "unigine-heaven"}); err != nil {
		t.Fatalf("pull+apply error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(applyTarget, "shaders_320.db")); err != nil {
		t.Fatalf("expected pulled+applied shaders_320.db: %v", err)
	}
}
