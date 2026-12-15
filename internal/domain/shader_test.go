package domain

import (
	"bytes"
	"errors"
	"testing"
)

func TestShaderEntryValidate(t *testing.T) {
	validKey := bytes.Repeat([]byte{0xAB}, ExpectedKeyLen)
	validVal := append([]byte{'M', 'T', 'L', 'B'}, []byte("air64-apple-macosx15.0.0")...)

	tests := []struct {
		name    string
		entry   ShaderEntry
		wantErr error
	}{
		{
			name:  "valid 40-byte key and MTLB header",
			entry: ShaderEntry{Key: validKey, Value: validVal},
		},
		{
			name:    "rejects short key",
			entry:   ShaderEntry{Key: validKey[:39], Value: validVal},
			wantErr: ErrInvalidKeyLength,
		},
		{
			name:    "rejects long key",
			entry:   ShaderEntry{Key: append(validKey, 0x01), Value: validVal},
			wantErr: ErrInvalidKeyLength,
		},
		{
			name:    "rejects non-MTLB blob",
			entry:   ShaderEntry{Key: validKey, Value: []byte("NOT_METAL")},
			wantErr: ErrInvalidMTLBMagic,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.entry.Validate()
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Validate() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestExtractAIRTarget(t *testing.T) {
	tests := []struct {
		name string
		blob []byte
		want string
	}{
		{
			name: "extracts macOS 15 AIR triple",
			blob: []byte("MTLB\x00\x01air64-apple-macosx15.0.0\x00airconv_generated.metal"),
			want: "air64-apple-macosx15.0.0",
		},
		{
			name: "returns unknown when triple absent",
			blob: []byte("MTLB\x00\x01payload"),
			want: "unknown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExtractAIRTarget(tt.blob); got != tt.want {
				t.Fatalf("ExtractAIRTarget() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidateGameID(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		wantErr bool
	}{
		{name: "valid slug", id: "unigine-heaven_4.0", wantErr: false},
		{name: "rejects path traversal", id: "../evil", wantErr: true},
		{name: "rejects empty", id: "", wantErr: true},
		{name: "rejects spaces", id: "gta 6", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateGameID(tt.id)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateGameID(%q) error = %v, wantErr %v", tt.id, err, tt.wantErr)
			}
		})
	}
}

func TestValidateDBName(t *testing.T) {
	tests := []struct {
		name    string
		dbName  string
		wantErr bool
	}{
		{name: "valid dxmt db", dbName: "shaders_320.db", wantErr: false},
		{name: "rejects path traversal", dbName: "../../evil.db", wantErr: true},
		{name: "rejects slash", dbName: "sub/shaders.db", wantErr: true},
		{name: "rejects non-db extension", dbName: "shaders.txt", wantErr: true},
		{name: "rejects empty", dbName: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateDBName(tt.dbName)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateDBName(%q) error = %v, wantErr %v", tt.dbName, err, tt.wantErr)
			}
		})
	}
}

func TestValidateSHA256AndShortHash(t *testing.T) {
	valid := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := ValidateSHA256(valid); err != nil {
		t.Fatalf("ValidateSHA256(valid) error = %v", err)
	}
	for _, bad := range []string{"", "short", "../../etc/passwd", valid[:63] + "z"} {
		if err := ValidateSHA256(bad); !errors.Is(err, ErrInvalidSHA256) {
			t.Fatalf("ValidateSHA256(%q) = %v, want ErrInvalidSHA256", bad, err)
		}
	}
	if got := ShortHash("abc"); got != "abc" {
		t.Fatalf("ShortHash(short) = %q, want abc", got)
	}
	if got := ShortHash(valid); got != valid[:12] {
		t.Fatalf("ShortHash(valid) = %q, want %q", got, valid[:12])
	}
}
