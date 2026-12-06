package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joscaz/aircache/internal/domain"
)

func TestStorePutResolveAndApply(t *testing.T) {
	tmp := t.TempDir()
	st := New(filepath.Join(tmp, "aircache"))

	srcDB := filepath.Join(tmp, "shaders_320.db")
	content := []byte("MTLB-test-db-content")
	if err := os.WriteFile(srcDB, content, 0o644); err != nil {
		t.Fatal(err)
	}

	const testHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	entry, err := st.Put(srcDB, domain.Manifest{
		GameID:      "unigine-heaven",
		DBName:      "shaders_320.db",
		TableName:   "cache_26",
		AIRTarget:   "air64-apple-macosx15.0.0",
		ShaderCount: 153,
		SizeBytes:   int64(len(content)),
		SHA256:      testHash,
	})
	if err != nil {
		t.Fatalf("Put() error = %v", err)
	}
	if entry.Manifest.SHA256 != testHash {
		t.Fatalf("got sha %q, want %q", entry.Manifest.SHA256, testHash)
	}

	// Resolve by game ID and by hash prefix.
	byGame, err := st.Resolve("unigine-heaven")
	if err != nil {
		t.Fatalf("Resolve(game) error = %v", err)
	}
	byPrefix, err := st.Resolve(testHash[:12])
	if err != nil {
		t.Fatalf("Resolve(prefix) error = %v", err)
	}
	if byGame.DBPath != byPrefix.DBPath {
		t.Fatalf("Resolve mismatch: %s vs %s", byGame.DBPath, byPrefix.DBPath)
	}

	// Apply clears stale WAL sidecars and installs the clean DB atomically.
	targetDir := filepath.Join(tmp, "game-cache")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	staleWAL := filepath.Join(targetDir, "shaders_320.db-wal")
	if err := os.WriteFile(staleWAL, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, installedPath, err := st.Apply("unigine-heaven", targetDir)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if _, err := os.Stat(staleWAL); !os.IsNotExist(err) {
		t.Fatalf("expected stale WAL to be removed")
	}
	gotBytes, err := os.ReadFile(installedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != string(content) {
		t.Fatalf("installed bytes = %q, want %q", gotBytes, content)
	}

	list, err := st.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(list) != 1 || list[0].Manifest.GameID != "unigine-heaven" {
		t.Fatalf("unexpected List(): %+v", list)
	}
}
