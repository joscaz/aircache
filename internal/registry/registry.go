package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/joscaz/aircache/internal/domain"
	"github.com/joscaz/aircache/internal/dxmt"
	"github.com/joscaz/aircache/internal/store"
)

const (
	// IndexVersion is the current schema version of registry index.json.
	IndexVersion = 1

	// MaxBlobBytes bounds downloaded shader cache blobs (512 MiB).
	MaxBlobBytes = 512 << 20
)

var (
	ErrNotFound          = errors.New("cache entry not found in registry")
	ErrDigestMismatch    = errors.New("downloaded cache digest mismatch")
	ErrUnsafeBlobPath    = errors.New("unsafe blob path in registry index")
	ErrInsecureTokenHTTP = errors.New("refusing to send bearer token over cleartext HTTP")
)

// Index describes the static HTTP/file binary cache index (<base>/index.json).
type Index struct {
	Version   int                   `json:"version"`
	UpdatedAt time.Time             `json:"updated_at"`
	Games     map[string]IndexEntry `json:"games"`
}

// IndexEntry binds a game manifest to its immutable content-addressed blob path.
type IndexEntry struct {
	domain.Manifest
	BlobPath string `json:"blob_path"`
}

// Client pulls and pushes DXMT shader caches against an HTTP(S) or local directory registry.
type Client struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

// NewClient constructs a registry client for an HTTP(S) URL or local directory (or file:// URL).
func NewClient(baseURL, token string) (*Client, error) {
	trimmed := strings.TrimSpace(baseURL)
	if trimmed == "" {
		return nil, errors.New("registry URL or path is required")
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if token != "" && strings.HasPrefix(trimmed, "http://") {
		u, err := url.Parse(trimmed)
		if err != nil || !isLoopbackHost(u.Hostname()) {
			return nil, fmt.Errorf("%w: %s (use https://)", ErrInsecureTokenHTTP, trimmed)
		}
	}
	return &Client{
		BaseURL: trimmed,
		Token:   token,
		HTTPClient: &http.Client{
			Timeout: 2 * time.Minute,
		},
	}, nil
}

// PullResult summarizes a verified pull into the local store.
type PullResult struct {
	Entry      store.Entry
	RemotePath string
}

// FetchIndex retrieves and parses index.json from the registry.
func (c *Client) FetchIndex(ctx context.Context) (Index, error) {
	if localRoot, ok := c.localRoot(); ok {
		return readLocalIndex(localRoot)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/index.json", nil)
	if err != nil {
		return Index{}, fmt.Errorf("build index request: %w", err)
	}
	c.applyAuth(req)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return Index{}, fmt.Errorf("fetch registry index: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return Index{Version: IndexVersion, Games: map[string]IndexEntry{}}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return Index{}, fmt.Errorf("fetch registry index: unexpected HTTP %d", resp.StatusCode)
	}

	var idx Index
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&idx); err != nil {
		return Index{}, fmt.Errorf("decode registry index: %w", err)
	}
	if idx.Games == nil {
		idx.Games = map[string]IndexEntry{}
	}
	return idx, nil
}

// Pull downloads, verifies (SHA-256 + full MTLB row validation), and commits a cache into st.
func (c *Client) Pull(ctx context.Context, ref string, st *store.Store) (PullResult, error) {
	if strings.TrimSpace(ref) == "" {
		return PullResult{}, errors.New("cache reference is required")
	}
	idx, err := c.FetchIndex(ctx)
	if err != nil {
		return PullResult{}, err
	}

	remote, err := resolveIndexEntry(idx, ref)
	if err != nil {
		return PullResult{}, err
	}
	if err := domain.ValidateGameID(remote.GameID); err != nil {
		return PullResult{}, fmt.Errorf("invalid remote game_id: %w", err)
	}
	if err := validateBlobPath(remote.BlobPath); err != nil {
		return PullResult{}, err
	}
	if err := domain.ValidateSHA256(remote.SHA256); err != nil {
		return PullResult{}, fmt.Errorf("invalid remote sha256: %w", err)
	}

	dbName := remote.DBName
	if dbName == "" {
		dbName = path.Base(remote.BlobPath)
	}
	if err := domain.ValidateDBName(dbName); err != nil {
		return PullResult{}, fmt.Errorf("invalid remote db_name: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "aircache-pull-*")
	if err != nil {
		return PullResult{}, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	rawPath := filepath.Join(tmpDir, "raw-"+dbName)
	gotHash, err := c.downloadBlob(ctx, remote.BlobPath, rawPath)
	if err != nil {
		return PullResult{}, err
	}
	if !strings.EqualFold(gotHash, remote.SHA256) {
		return PullResult{}, fmt.Errorf("%w: got %s, manifest expects %s", ErrDigestMismatch, gotHash, remote.SHA256)
	}

	// Re-validate every shader row (40-byte key, MTLB magic, matching table & AIR target)
	// and rebuild a clean SQLite database so remote files cannot inject triggers or junk tables.
	cleanPath := filepath.Join(tmpDir, dbName)
	exported, err := dxmt.ExportClean(ctx, rawPath, cleanPath)
	if err != nil {
		return PullResult{}, fmt.Errorf("validate pulled cache: %w", err)
	}
	if remote.TableName != "" && exported.TableName != remote.TableName {
		return PullResult{}, fmt.Errorf("table mismatch: pulled %s, manifest expects %s", exported.TableName, remote.TableName)
	}
	if remote.AIRTarget != "" && exported.AIRTarget != remote.AIRTarget {
		return PullResult{}, fmt.Errorf("AIR target mismatch: pulled %s, manifest expects %s", exported.AIRTarget, remote.AIRTarget)
	}

	entry, err := st.Put(cleanPath, domain.Manifest{
		Version:     domain.ManifestVersion,
		GameID:      remote.GameID,
		Backend:     domain.BackendDXMT,
		DBName:      dbName,
		TableName:   exported.TableName,
		AIRTarget:   exported.AIRTarget,
		ShaderCount: exported.ShaderCount,
		SizeBytes:   exported.SizeBytes,
		SHA256:      exported.SHA256,
		CreatedAt:   remote.CreatedAt,
	})
	if err != nil {
		return PullResult{}, err
	}

	return PullResult{
		Entry:      entry,
		RemotePath: remote.BlobPath,
	}, nil
}

// Push uploads a local store entry's blob and updates index.json in the target registry.
func (c *Client) Push(ctx context.Context, entry store.Entry) (IndexEntry, error) {
	if err := domain.ValidateGameID(entry.Manifest.GameID); err != nil {
		return IndexEntry{}, err
	}
	if entry.Manifest.SHA256 == "" {
		return IndexEntry{}, errors.New("entry manifest sha256 is required")
	}
	dbName := entry.Manifest.DBName
	if dbName == "" {
		dbName = filepath.Base(entry.DBPath)
	}

	// Verify local blob matches its manifest SHA-256 before publishing.
	actualHash, err := dxmt.FileSHA256(entry.DBPath)
	if err != nil {
		return IndexEntry{}, err
	}
	if !strings.EqualFold(actualHash, entry.Manifest.SHA256) {
		return IndexEntry{}, fmt.Errorf("%w: local file %s != manifest %s", ErrDigestMismatch, actualHash, entry.Manifest.SHA256)
	}

	blobPath := path.Join("blobs", entry.Manifest.SHA256, dbName)
	idxEntry := IndexEntry{
		Manifest: entry.Manifest,
		BlobPath: blobPath,
	}

	if localRoot, ok := c.localRoot(); ok {
		return idxEntry, c.pushLocal(localRoot, entry.DBPath, idxEntry)
	}

	if err := c.uploadBlobHTTP(ctx, entry.DBPath, blobPath); err != nil {
		return IndexEntry{}, err
	}

	idx, err := c.FetchIndex(ctx)
	if err != nil {
		return IndexEntry{}, err
	}
	idx.Version = IndexVersion
	idx.UpdatedAt = time.Now().UTC()
	if idx.Games == nil {
		idx.Games = map[string]IndexEntry{}
	}
	idx.Games[entry.Manifest.GameID] = idxEntry

	if err := c.uploadIndexHTTP(ctx, idx); err != nil {
		return IndexEntry{}, err
	}
	return idxEntry, nil
}

func (c *Client) downloadBlob(ctx context.Context, blobPath, dstPath string) (string, error) {
	if localRoot, ok := c.localRoot(); ok {
		srcPath := filepath.Join(localRoot, filepath.FromSlash(blobPath))
		return copyAndHash(srcPath, dstPath)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/"+blobPath, nil)
	if err != nil {
		return "", fmt.Errorf("build blob request: %w", err)
	}
	c.applyAuth(req)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("download blob %s: %w", blobPath, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download blob %s: unexpected HTTP %d", blobPath, resp.StatusCode)
	}

	return writeAndHash(io.LimitReader(resp.Body, MaxBlobBytes+1), dstPath)
}

func (c *Client) uploadBlobHTTP(ctx context.Context, srcPath, blobPath string) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open blob %s: %w", srcPath, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat blob %s: %w", srcPath, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.BaseURL+"/"+blobPath, f)
	if err != nil {
		return fmt.Errorf("build upload request: %w", err)
	}
	req.ContentLength = info.Size()
	req.Header.Set("Content-Type", "application/vnd.sqlite3")
	c.applyAuth(req)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("upload blob %s: %w", blobPath, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("upload blob %s: unexpected HTTP %d", blobPath, resp.StatusCode)
	}
	return nil
}

func (c *Client) uploadIndexHTTP(ctx context.Context, idx Index) error {
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal index: %w", err)
	}
	data = append(data, '\n')

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.BaseURL+"/index.json", bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("build index upload request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyAuth(req)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("upload index.json: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("upload index.json: unexpected HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) pushLocal(root, srcDBPath string, entry IndexEntry) error {
	dstBlob := filepath.Join(root, filepath.FromSlash(entry.BlobPath))
	if err := os.MkdirAll(filepath.Dir(dstBlob), 0o755); err != nil {
		return fmt.Errorf("create local registry blob dir: %w", err)
	}
	if _, err := copyAndHash(srcDBPath, dstBlob); err != nil {
		return fmt.Errorf("write local registry blob: %w", err)
	}

	idx, err := readLocalIndex(root)
	if err != nil {
		return err
	}
	idx.Version = IndexVersion
	idx.UpdatedAt = time.Now().UTC()
	idx.Games[entry.GameID] = entry

	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal index: %w", err)
	}
	data = append(data, '\n')

	tmpIndex := filepath.Join(root, fmt.Sprintf(".index-%d.tmp", time.Now().UnixNano()))
	if err := os.WriteFile(tmpIndex, data, 0o644); err != nil {
		return fmt.Errorf("write temp index: %w", err)
	}
	if err := os.Rename(tmpIndex, filepath.Join(root, "index.json")); err != nil {
		_ = os.Remove(tmpIndex)
		return fmt.Errorf("commit index.json: %w", err)
	}
	return nil
}

func (c *Client) localRoot() (string, bool) {
	if strings.HasPrefix(c.BaseURL, "http://") || strings.HasPrefix(c.BaseURL, "https://") {
		return "", false
	}
	if strings.HasPrefix(c.BaseURL, "file://") {
		if u, err := url.Parse(c.BaseURL); err == nil {
			return u.Path, true
		}
	}
	return c.BaseURL, true
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *Client) applyAuth(req *http.Request) {
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func readLocalIndex(root string) (Index, error) {
	data, err := os.ReadFile(filepath.Join(root, "index.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Index{Version: IndexVersion, Games: map[string]IndexEntry{}}, nil
		}
		return Index{}, fmt.Errorf("read local index: %w", err)
	}
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		return Index{}, fmt.Errorf("parse local index: %w", err)
	}
	if idx.Games == nil {
		idx.Games = map[string]IndexEntry{}
	}
	return idx, nil
}

func resolveIndexEntry(idx Index, ref string) (IndexEntry, error) {
	if entry, ok := idx.Games[ref]; ok {
		if entry.GameID == "" {
			entry.GameID = ref
		}
		return entry, nil
	}

	var matches []IndexEntry
	for gameID, entry := range idx.Games {
		if entry.GameID == "" {
			entry.GameID = gameID
		}
		if entry.SHA256 == ref || strings.HasPrefix(entry.SHA256, ref) {
			matches = append(matches, entry)
		}
	}
	switch len(matches) {
	case 0:
		return IndexEntry{}, fmt.Errorf("%w: %q", ErrNotFound, ref)
	case 1:
		return matches[0], nil
	default:
		return IndexEntry{}, fmt.Errorf("ambiguous registry reference %q matches %d entries", ref, len(matches))
	}
}

func validateBlobPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return fmt.Errorf("%w: %q", ErrUnsafeBlobPath, p)
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return fmt.Errorf("%w: %q", ErrUnsafeBlobPath, p)
	}
	return nil
}

func copyAndHash(srcPath, dstPath string) (string, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", srcPath, err)
	}
	defer in.Close()
	return writeAndHash(io.LimitReader(in, MaxBlobBytes+1), dstPath)
}

func writeAndHash(r io.Reader, dstPath string) (string, error) {
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", fmt.Errorf("create %s: %w", dstPath, err)
	}

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), r)
	if err != nil {
		out.Close()
		_ = os.Remove(dstPath)
		return "", fmt.Errorf("write %s: %w", dstPath, err)
	}
	if n > MaxBlobBytes {
		out.Close()
		_ = os.Remove(dstPath)
		return "", fmt.Errorf("blob exceeds maximum size of %d bytes", MaxBlobBytes)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dstPath)
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
