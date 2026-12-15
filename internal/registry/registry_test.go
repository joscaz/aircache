package registry

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/joscaz/aircache/internal/domain"
	"github.com/joscaz/aircache/internal/dxmt"
	"github.com/joscaz/aircache/internal/store"
	_ "modernc.org/sqlite"
)

func seedStoreWithValidCache(t *testing.T, st *store.Store, gameID string) store.Entry {
	t.Helper()
	tmp := t.TempDir()
	rawDB := filepath.Join(tmp, "shaders_320.db")

	db, err := sql.Open("sqlite", rawDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE cache_26 (key BLOB PRIMARY KEY, value BLOB NOT NULL);"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{0x42}, domain.ExpectedKeyLen)
	val := []byte("MTLB\x01\x00air64-apple-macosx15.0.0\x00shader")
	if _, err := db.Exec("INSERT INTO cache_26 (key, value) VALUES (?, ?);", key, val); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	cleanDB := filepath.Join(tmp, "clean", "shaders_320.db")
	exp, err := dxmt.ExportClean(context.Background(), rawDB, cleanDB)
	if err != nil {
		t.Fatalf("ExportClean: %v", err)
	}
	entry, err := st.Put(cleanDB, domain.Manifest{
		GameID:      gameID,
		DBName:      exp.DBName,
		TableName:   exp.TableName,
		AIRTarget:   exp.AIRTarget,
		ShaderCount: exp.ShaderCount,
		SizeBytes:   exp.SizeBytes,
		SHA256:      exp.SHA256,
	})
	if err != nil {
		t.Fatalf("store.Put: %v", err)
	}
	return entry
}

func TestPushAndPullHTTP(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	var (
		mu         sync.Mutex
		files      = map[string][]byte{}
		seenBearer string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/")
		switch r.Method {
		case http.MethodPut:
			seenBearer = r.Header.Get("Authorization")
			data, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			files[key] = data
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			data, ok := files[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	srcStore := store.New(filepath.Join(tmp, "store-src"))
	dstStore := store.New(filepath.Join(tmp, "store-dst"))
	entry := seedStoreWithValidCache(t, srcStore, "unigine-heaven")

	client, err := NewClient(srv.URL, "secret-token")
	if err != nil {
		t.Fatal(err)
	}

	pushed, err := client.Push(ctx, entry)
	if err != nil {
		t.Fatalf("Push() error = %v", err)
	}
	if seenBearer != "Bearer secret-token" {
		t.Fatalf("got auth %q, want Bearer secret-token", seenBearer)
	}
	if !strings.HasPrefix(pushed.BlobPath, "blobs/") {
		t.Fatalf("unexpected BlobPath %q", pushed.BlobPath)
	}

	pulled, err := client.Pull(ctx, "unigine-heaven", dstStore)
	if err != nil {
		t.Fatalf("Pull() error = %v", err)
	}
	if pulled.Entry.Manifest.SHA256 != entry.Manifest.SHA256 {
		t.Fatalf("pulled sha = %s, want %s", pulled.Entry.Manifest.SHA256, entry.Manifest.SHA256)
	}
	if pulled.Entry.Manifest.ShaderCount != 1 {
		t.Fatalf("pulled ShaderCount = %d, want 1", pulled.Entry.Manifest.ShaderCount)
	}
}

func TestPullRejectsTamperedBlob(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	regDir := filepath.Join(tmp, "registry")
	srcStore := store.New(filepath.Join(tmp, "store-src"))
	dstStore := store.New(filepath.Join(tmp, "store-dst"))
	entry := seedStoreWithValidCache(t, srcStore, "unigine-heaven")

	client, err := NewClient(regDir, "")
	if err != nil {
		t.Fatal(err)
	}
	pushed, err := client.Push(ctx, entry)
	if err != nil {
		t.Fatalf("Push(local) error = %v", err)
	}

	// Tamper with the stored blob bytes on disk.
	blobFile := filepath.Join(regDir, filepath.FromSlash(pushed.BlobPath))
	if err := os.WriteFile(blobFile, []byte("corrupted-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = client.Pull(ctx, "unigine-heaven", dstStore)
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("Pull(tampered) error = %v, want %v", err, ErrDigestMismatch)
	}
}

func TestValidateBlobPath(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{name: "valid content-addressed path", path: "blobs/abc123/shaders_320.db", wantErr: false},
		{name: "rejects traversal", path: "../secret.db", wantErr: true},
		{name: "rejects absolute path", path: "/etc/passwd", wantErr: true},
		{name: "rejects empty path", path: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateBlobPath(tt.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateBlobPath(%q) error = %v, wantErr %v", tt.path, err, tt.wantErr)
			}
		})
	}
}

func TestPullRejectsUnsafeRemoteDBName(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	regDir := filepath.Join(tmp, "registry")
	dstStore := store.New(filepath.Join(tmp, "store-dst"))

	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatal(err)
	}
	maliciousIndex := `{
  "version": 1,
  "games": {
    "evil-game": {
      "game_id": "evil-game",
      "db_name": "../../../../pwned.db",
      "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
      "blob_path": "blobs/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef/shaders_320.db"
    }
  }
}`
	if err := os.WriteFile(filepath.Join(regDir, "index.json"), []byte(maliciousIndex), 0o644); err != nil {
		t.Fatal(err)
	}

	client, err := NewClient(regDir, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Pull(ctx, "evil-game", dstStore)
	if !errors.Is(err, domain.ErrInvalidDBName) {
		t.Fatalf("Pull(malicious db_name) = %v, want ErrInvalidDBName", err)
	}
}

func TestNewClientRejectsTokenOverNonLoopbackHTTP(t *testing.T) {
	if _, err := NewClient("http://cache.example.com", "secret"); !errors.Is(err, ErrInsecureTokenHTTP) {
		t.Fatalf("NewClient(http+token) = %v, want ErrInsecureTokenHTTP", err)
	}
	if _, err := NewClient("https://cache.example.com", "secret"); err != nil {
		t.Fatalf("NewClient(https+token) unexpected error: %v", err)
	}
	if _, err := NewClient("http://127.0.0.1:8080", "secret"); err != nil {
		t.Fatalf("NewClient(loopback+token) unexpected error: %v", err)
	}
}
