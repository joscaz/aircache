package domain

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"time"
)

const (
	// ExpectedKeyLen is the byte length of a DXMT shader cache key.
	ExpectedKeyLen = 40

	// BackendDXMT identifies the DXMT Direct3D 10/11-to-Metal backend.
	BackendDXMT = "dxmt"

	// ManifestVersion is the current schema version of manifest.json.
	ManifestVersion = 1
)

// MTLBMagic is the 4-byte header of an Apple Metal AIR library (.metallib).
var MTLBMagic = []byte{'M', 'T', 'L', 'B'}

var (
	ErrInvalidKeyLength      = errors.New("invalid shader key length")
	ErrInvalidMTLBMagic      = errors.New("invalid Metal library magic header")
	ErrInvalidGameID         = errors.New("invalid game id")
	ErrInvalidTableName      = errors.New("invalid dxmt cache table name")
	ErrInvalidDBName         = errors.New("invalid dxmt database filename")
	ErrInvalidSHA256         = errors.New("invalid sha256 hex digest")
	ErrConflictingShader     = errors.New("conflicting shader value for identical key")
	ErrIncompatibleAIRTarget = errors.New("incompatible Metal AIR target")
)

var (
	airTargetRe = regexp.MustCompile(`air64-apple-macosx[0-9]+(?:\.[0-9]+)*`)
	gameIDRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	tableNameRe = regexp.MustCompile(`^cache_[0-9]+$`)
	dbNameRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}\.db$`)
	sha256Re    = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// ShaderEntry represents a single content-addressed shader row in a DXMT SQLite cache.
type ShaderEntry struct {
	Key   []byte
	Value []byte
}

// Validate checks that the entry matches DXMT's 40-byte key and Metal AIR (.metallib) format.
func (e ShaderEntry) Validate() error {
	if len(e.Key) != ExpectedKeyLen {
		return fmt.Errorf("%w: got %d bytes, want %d", ErrInvalidKeyLength, len(e.Key), ExpectedKeyLen)
	}
	if !bytes.HasPrefix(e.Value, MTLBMagic) {
		return fmt.Errorf("%w: missing MTLB prefix", ErrInvalidMTLBMagic)
	}
	return nil
}

// ExtractAIRTarget scans a Metal AIR library blob for its target triple (e.g., air64-apple-macosx15.0.0).
func ExtractAIRTarget(blob []byte) string {
	match := airTargetRe.Find(blob)
	if match == nil {
		return "unknown"
	}
	return string(match)
}

// ValidateGameID ensures a game identifier is safe for filesystem store paths.
func ValidateGameID(id string) error {
	if !gameIDRe.MatchString(id) {
		return fmt.Errorf("%w: %q (must match [a-zA-Z0-9][a-zA-Z0-9._-]{0,127})", ErrInvalidGameID, id)
	}
	return nil
}

// ValidateTableName ensures a DXMT SQLite cache table name is safe to interpolate into SQL.
func ValidateTableName(name string) error {
	if !tableNameRe.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrInvalidTableName, name)
	}
	return nil
}

// ValidateDBName ensures a database filename is a safe single-segment .db filename (no path traversal).
func ValidateDBName(name string) error {
	if !dbNameRe.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrInvalidDBName, name)
	}
	return nil
}

// ValidateSHA256 ensures a digest is a 64-character hex SHA-256 string (safe for store paths).
func ValidateSHA256(digest string) error {
	if !sha256Re.MatchString(digest) {
		return fmt.Errorf("%w: %q", ErrInvalidSHA256, digest)
	}
	return nil
}

// ShortHash safely truncates a digest to 12 characters without panicking on short inputs.
func ShortHash(digest string) string {
	if len(digest) <= 12 {
		return digest
	}
	return digest[:12]
}

// Manifest describes an immutable shader cache entry in the local store.
type Manifest struct {
	Version     int       `json:"version"`
	GameID      string    `json:"game_id"`
	Backend     string    `json:"backend"`
	DBName      string    `json:"db_name"`
	TableName   string    `json:"table_name"`
	AIRTarget   string    `json:"air_target"`
	ShaderCount int       `json:"shader_count"`
	SizeBytes   int64     `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	CreatedAt   time.Time `json:"created_at"`
}

// InspectReport summarizes the contents and integrity of a DXMT SQLite shader cache.
type InspectReport struct {
	Path          string   `json:"path"`
	DBName        string   `json:"db_name"`
	TableName     string   `json:"table_name"`
	ShaderCount   int      `json:"shader_count"`
	InvalidCount  int      `json:"invalid_count"`
	AIRTargets    []string `json:"air_targets"`
	SizeBytes     int64    `json:"size_bytes"`
	SHA256        string   `json:"sha256"`
	TotalBlobSize int64    `json:"total_blob_size"`
}
