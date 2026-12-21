package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// namedDialector overrides only the dialect name; the embedded SQLite dialector
// supplies the rest of the interface, so no engine connection is needed.
type namedDialector struct {
	gorm.Dialector
	name string
}

func (d namedDialector) Name() string { return d.name }

func TestSoftwareReleaseAssetsJSONGormDBDataType(t *testing.T) {
	base := sqlite.Open(":memory:")
	cases := []struct {
		dialect string
		want    string
	}{
		{"sqlite", "text"},
		{"mysql", "longtext"},
		{"postgres", "text"},
	}
	for _, tc := range cases {
		t.Run(tc.dialect, func(t *testing.T) {
			db := &gorm.DB{Config: &gorm.Config{Dialector: namedDialector{Dialector: base, name: tc.dialect}}}
			if got := SoftwareReleaseAssetsJSON("").GormDBDataType(db, nil); got != tc.want {
				t.Fatalf("GormDBDataType(%s) = %q, want %q", tc.dialect, got, tc.want)
			}
		})
	}
}

func TestSoftwareReleaseAssetsEncodeDecode(t *testing.T) {
	digestA := strings.Repeat("a", 64)
	digestB := strings.Repeat("b", 64)
	encoded, err := EncodeSoftwareReleaseAssets([]SoftwareReleaseAsset{
		{Name: "b.bin", Size: 2, SHA256: strings.ToUpper(digestB)},
		{Name: "a.bin", Size: 1, SHA256: digestA, Private: true},
	})
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	decoded, err := DecodeSoftwareReleaseAssets(encoded)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if len(decoded) != 2 || decoded[0].Name != "a.bin" || decoded[1].Name != "b.bin" {
		t.Fatalf("decoded = %#v, want sorted a.bin, b.bin", decoded)
	}
	if decoded[1].SHA256 != digestB {
		t.Fatalf("decoded digest = %q, want lowercase %q", decoded[1].SHA256, digestB)
	}
}

func TestSoftwareReleaseAssetsBoundsAndStrictness(t *testing.T) {
	validDigest := strings.Repeat("a", 64)
	tooMany := make([]SoftwareReleaseAsset, MaxSoftwareReleaseAssetEntries+1)
	for i := range tooMany {
		tooMany[i] = SoftwareReleaseAsset{Name: fmt.Sprintf("file-%05d.bin", i), Size: 1, SHA256: validDigest}
	}

	encodeCases := []struct {
		name   string
		assets []SoftwareReleaseAsset
	}{
		{"too many entries", tooMany},
		{"oversized encoding", []SoftwareReleaseAsset{{Name: strings.Repeat("a", MaxSoftwareReleaseAssetsBytes), Size: 1, SHA256: validDigest}}},
		{"empty name", []SoftwareReleaseAsset{{Name: "", Size: 1, SHA256: validDigest}}},
		{"nested name", []SoftwareReleaseAsset{{Name: "dir/file.bin", Size: 1, SHA256: validDigest}}},
		{"negative size", []SoftwareReleaseAsset{{Name: "file.bin", Size: -1, SHA256: validDigest}}},
		{"invalid digest", []SoftwareReleaseAsset{{Name: "file.bin", Size: 1, SHA256: "short"}}},
		{"duplicate name", []SoftwareReleaseAsset{
			{Name: "file.bin", Size: 1, SHA256: validDigest},
			{Name: "file.bin", Size: 2, SHA256: validDigest},
		}},
	}
	for _, tc := range encodeCases {
		t.Run("encode "+tc.name, func(t *testing.T) {
			if _, err := EncodeSoftwareReleaseAssets(tc.assets); err == nil {
				t.Fatal("Encode() error = nil, want rejection")
			}
		})
	}

	valid, err := EncodeSoftwareReleaseAssets([]SoftwareReleaseAsset{{Name: "a.bin", Size: 1, SHA256: validDigest}})
	if err != nil {
		t.Fatalf("encode valid snapshot: %v", err)
	}
	two, err := EncodeSoftwareReleaseAssets([]SoftwareReleaseAsset{
		{Name: "a.bin", Size: 1, SHA256: validDigest},
		{Name: "b.bin", Size: 1, SHA256: validDigest},
	})
	if err != nil {
		t.Fatalf("encode two-entry snapshot: %v", err)
	}
	var reversed []SoftwareReleaseAsset
	if err := json.Unmarshal([]byte(two), &reversed); err != nil {
		t.Fatalf("decode two-entry snapshot: %v", err)
	}
	reversed[0], reversed[1] = reversed[1], reversed[0]
	reversedJSON, err := json.Marshal(reversed)
	if err != nil {
		t.Fatalf("encode reversed snapshot: %v", err)
	}
	decodeCases := []struct {
		name  string
		value string
	}{
		{"unknown field", strings.Replace(valid, `}]`, `,"extra":true}]`, 1)},
		{"trailing data", valid + ` []`},
		{"non-canonical order", string(reversedJSON)},
		{"uppercase digest", strings.Replace(valid, validDigest, strings.ToUpper(validDigest), 1)},
		{"over bound", strings.Repeat("a", MaxSoftwareReleaseAssetsBytes+1)},
		{"invalid digest", `[{"name":"a.bin","size":1,"sha256":"short"}]`},
	}
	for _, tc := range decodeCases {
		t.Run("decode "+tc.name, func(t *testing.T) {
			if _, err := DecodeSoftwareReleaseAssets(tc.value); err == nil {
				t.Fatal("Decode() error = nil, want rejection")
			}
		})
	}

	if assets, err := DecodeSoftwareReleaseAssets(""); err != nil || len(assets) != 0 {
		t.Fatalf("Decode(\"\") = %#v, %v; want an empty snapshot", assets, err)
	}
	if _, err := DecodeSoftwareReleaseAssets(valid); err != nil {
		t.Fatalf("Decode(valid) error = %v", err)
	}
}
