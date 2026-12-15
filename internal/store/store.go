package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/joscaz/aircache/internal/domain"
)

// Store manages an immutable, content-addressed local shader cache store.
//
// Layout:
//
//	<root>/store/<sha256>/<db_name>       (0444 read-only)
//	<root>/store/<sha256>/manifest.json   (0444 read-only)
//	<root>/games/<game_id> -> ../store/<sha256>
type Store struct {
	Root string
}

// Entry represents a resolved store artifact on disk.
type Entry struct {
	Manifest domain.Manifest
	Dir      string
	DBPath   string
}

// DefaultRoot returns ~/.local/share/aircache (or $AIRCACHE_HOME if set).
func DefaultRoot() (string, error) {
	if env := os.Getenv("AIRCACHE_HOME"); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".local", "share", "aircache"), nil
}

// New creates a Store rooted at root.
func New(root string) *Store {
	return &Store{Root: root}
}

func (s *Store) storeDir() string { return filepath.Join(s.Root, "store") }
func (s *Store) gamesDir() string { return filepath.Join(s.Root, "games") }

// Put moves a clean, validated DXMT database into the immutable store and updates the game pointer atomically.
func (s *Store) Put(cleanDBPath string, manifest domain.Manifest) (Entry, error) {
	if err := domain.ValidateGameID(manifest.GameID); err != nil {
		return Entry{}, err
	}
	if err := domain.ValidateSHA256(manifest.SHA256); err != nil {
		return Entry{}, err
	}
	manifest.SHA256 = strings.ToLower(manifest.SHA256)
	if manifest.DBName == "" {
		manifest.DBName = filepath.Base(cleanDBPath)
	}
	if err := domain.ValidateDBName(manifest.DBName); err != nil {
		return Entry{}, err
	}
	if manifest.Version == 0 {
		manifest.Version = domain.ManifestVersion
	}
	if manifest.Backend == "" {
		manifest.Backend = domain.BackendDXMT
	}
	if manifest.CreatedAt.IsZero() {
		manifest.CreatedAt = time.Now().UTC()
	}

	if err := os.MkdirAll(s.storeDir(), 0o755); err != nil {
		return Entry{}, fmt.Errorf("create store dir: %w", err)
	}
	if err := os.MkdirAll(s.gamesDir(), 0o755); err != nil {
		return Entry{}, fmt.Errorf("create games dir: %w", err)
	}

	finalDir := filepath.Join(s.storeDir(), manifest.SHA256)
	if _, err := os.Stat(finalDir); errors.Is(err, os.ErrNotExist) {
		tmpDir, err := os.MkdirTemp(s.storeDir(), ".tmp-*")
		if err != nil {
			return Entry{}, fmt.Errorf("create staging dir: %w", err)
		}
		defer os.RemoveAll(tmpDir)

		dstDB := filepath.Join(tmpDir, manifest.DBName)
		if err := copyFile(cleanDBPath, dstDB, 0o444); err != nil {
			return Entry{}, fmt.Errorf("stage db: %w", err)
		}

		manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return Entry{}, fmt.Errorf("marshal manifest: %w", err)
		}
		manifestBytes = append(manifestBytes, '\n')
		dstManifest := filepath.Join(tmpDir, "manifest.json")
		if err := os.WriteFile(dstManifest, manifestBytes, 0o444); err != nil {
			return Entry{}, fmt.Errorf("write manifest: %w", err)
		}

		if err := os.Rename(tmpDir, finalDir); err != nil {
			// Another concurrent writer may have won the race for the exact same content hash.
			if _, statErr := os.Stat(finalDir); statErr != nil {
				return Entry{}, fmt.Errorf("commit store entry: %w", err)
			}
		}
	}

	if err := s.linkGame(manifest.GameID, manifest.SHA256); err != nil {
		return Entry{}, err
	}

	return Entry{
		Manifest: manifest,
		Dir:      finalDir,
		DBPath:   filepath.Join(finalDir, manifest.DBName),
	}, nil
}

// Resolve looks up an entry by game ID or by full/prefix SHA-256 hash.
func (s *Store) Resolve(ref string) (Entry, error) {
	if ref == "" {
		return Entry{}, errors.New("cache reference is required")
	}

	// 1. Try game pointer symlink first (only if ref is a valid GameID to prevent path traversal).
	if err := domain.ValidateGameID(ref); err == nil {
		gameLink := filepath.Join(s.gamesDir(), ref)
		if target, err := filepath.EvalSymlinks(gameLink); err == nil {
			entry, err := loadEntry(target)
			if err != nil {
				return Entry{}, err
			}
			entry.Manifest.GameID = ref
			return entry, nil
		}
	}

	// 2. Try exact or unique prefix match in store/.
	entries, err := os.ReadDir(s.storeDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Entry{}, fmt.Errorf("cache %q not found (store is empty)", ref)
		}
		return Entry{}, fmt.Errorf("read store dir: %w", err)
	}

	var matches []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if e.Name() == ref || strings.HasPrefix(e.Name(), ref) {
			matches = append(matches, e.Name())
		}
	}

	switch len(matches) {
	case 0:
		return Entry{}, fmt.Errorf("cache %q not found", ref)
	case 1:
		dir := filepath.Join(s.storeDir(), matches[0])
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		return loadEntry(dir)
	default:
		return Entry{}, fmt.Errorf("ambiguous hash prefix %q matches %d entries", ref, len(matches))
	}
}

// Apply installs a stored shader cache atomically into targetDir (suitable for DXMT_SHADER_CACHE_PATH).
// Any stale SQLite sidecars (-wal, -shm, -lock) for the same DB name are cleared so DXMT starts clean.
func (s *Store) Apply(ref, targetDir string) (Entry, string, error) {
	entry, err := s.Resolve(ref)
	if err != nil {
		return Entry{}, "", err
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return Entry{}, "", fmt.Errorf("create target dir: %w", err)
	}

	dstPath := filepath.Join(targetDir, entry.Manifest.DBName)

	// Remove stale SQLite WAL/SHM/lock sidecars so DXMT doesn't replay an old WAL onto the new DB.
	for _, suffix := range []string{"-wal", "-shm", "-lock"} {
		_ = os.Remove(dstPath + suffix)
	}

	// Copy to a temp file in targetDir and rename atomically (0644 because DXMT opens it read-write).
	tmpFile, err := os.CreateTemp(targetDir, ".aircache-apply-*")
	if err != nil {
		return Entry{}, "", fmt.Errorf("create temp file in %s: %w", targetDir, err)
	}
	tmpPath := tmpFile.Name()
	tmpFile.Close()

	if err := copyFile(entry.DBPath, tmpPath, 0o644); err != nil {
		_ = os.Remove(tmpPath)
		return Entry{}, "", fmt.Errorf("copy cache to target: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		_ = os.Remove(tmpPath)
		return Entry{}, "", fmt.Errorf("chmod temp cache: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return Entry{}, "", fmt.Errorf("atomic install to %s: %w", dstPath, err)
	}

	return entry, dstPath, nil
}

// List returns all entries currently linked under games/ sorted by GameID.
func (s *Store) List() ([]Entry, error) {
	links, err := os.ReadDir(s.gamesDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read games dir: %w", err)
	}

	var result []Entry
	for _, l := range links {
		if strings.HasPrefix(l.Name(), ".") {
			continue
		}
		resolved, err := filepath.EvalSymlinks(filepath.Join(s.gamesDir(), l.Name()))
		if err != nil {
			continue
		}
		entry, err := loadEntry(resolved)
		if err != nil {
			continue
		}
		entry.Manifest.GameID = l.Name()
		result = append(result, entry)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Manifest.GameID < result[j].Manifest.GameID
	})
	return result, nil
}

func (s *Store) linkGame(gameID, sha string) error {
	relTarget := filepath.Join("..", "store", sha)
	linkPath := filepath.Join(s.gamesDir(), gameID)
	tmpLink := filepath.Join(s.gamesDir(), fmt.Sprintf(".tmp-%s-%d", gameID, time.Now().UnixNano()))

	if err := os.Symlink(relTarget, tmpLink); err != nil {
		return fmt.Errorf("create temp symlink: %w", err)
	}
	if err := os.Rename(tmpLink, linkPath); err != nil {
		_ = os.Remove(tmpLink)
		return fmt.Errorf("atomic update game pointer %s: %w", gameID, err)
	}
	return nil
}

func loadEntry(dir string) (Entry, error) {
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return Entry{}, fmt.Errorf("read manifest in %s: %w", dir, err)
	}
	var m domain.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Entry{}, fmt.Errorf("parse manifest in %s: %w", dir, err)
	}
	if err := domain.ValidateDBName(m.DBName); err != nil {
		return Entry{}, fmt.Errorf("invalid manifest db_name in %s: %w", dir, err)
	}
	dbPath := filepath.Join(dir, m.DBName)
	if _, err := os.Stat(dbPath); err != nil {
		return Entry{}, fmt.Errorf("missing db %s: %w", dbPath, err)
	}
	return Entry{
		Manifest: m,
		Dir:      dir,
		DBPath:   dbPath,
	}, nil
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
