package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joscaz/aircache/internal/domain"
	"github.com/joscaz/aircache/internal/store"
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
