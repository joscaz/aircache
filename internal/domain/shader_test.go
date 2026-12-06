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
