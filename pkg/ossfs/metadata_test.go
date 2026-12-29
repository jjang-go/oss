package ossfs

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAzureMetaKeyRoundTrip(t *testing.T) {
	cases := []struct {
		raw      string
		wantWire string
	}{
		{"author", "author"},
		{"app_version", "app_version"},
		{"oss-sha256", "oss_sha256"},
		{"app-env", "ossk_app_henv"},
		{"build.id", "ossk_build_x2eid"},
		{"2026-tag", "ossk_2026_htag"},
		{"_leading", "ossk___leading"},
		{"ossk_literal", "ossk_ossk__literal"},
		{"a-b_c.d", "ossk_a_hb__c_x2ed"},
	}

	for _, tc := range cases {
		encoded := EncodeAzureMetaKey(tc.raw)
		if encoded != tc.wantWire {
			t.Errorf("EncodeAzureMetaKey(%q) = %q, want %q", tc.raw, encoded, tc.wantWire)
		}
		if decoded := DecodeAzureMetaKey(encoded); decoded != tc.raw {
			t.Errorf("DecodeAzureMetaKey(%q) = %q, want %q", encoded, decoded, tc.raw)
		}
	}
	// 기존 비인코딩 Azure 키도 하위 호환으로 그대로 읽혀야 한다.
	if got := DecodeAzureMetaKey("legacy_key"); got != "legacy_key" {
		t.Fatalf("DecodeAzureMetaKey(legacy_key) = %q", got)
	}
}

func TestMetadataValueRoundTrip(t *testing.T) {
	cases := []struct {
		raw        string
		wantSame   bool
		wantPrefix string
	}{
		{"plain-ascii_123", true, ""},
		{"한국어-메타데이터", false, "oss-utf8:"},
		{"oss-utf8:already", false, "oss-utf8:"},
		{"line1\nline2", false, "oss-utf8:"},
	}

	for _, tc := range cases {
		encoded := EncodeMetadataValue(tc.raw)
		if tc.wantSame && encoded != tc.raw {
			t.Errorf("EncodeMetadataValue(%q) changed ASCII value to %q", tc.raw, encoded)
		}
		if tc.wantPrefix != "" && !strings.HasPrefix(encoded, tc.wantPrefix) {
			t.Errorf("EncodeMetadataValue(%q) = %q, missing prefix %q", tc.raw, encoded, tc.wantPrefix)
		}
		if decoded := DecodeMetadataValue(encoded); decoded != tc.raw {
			t.Errorf("DecodeMetadataValue(%q) = %q, want %q", encoded, decoded, tc.raw)
		}
	}
}

func TestSplitAndMergeMetadata(t *testing.T) {
	raw := map[string]string{
		"App-Env":          "prod",
		"oss-sha256":       "abc123",
		"OSS-INTERNAL-TMP": "x",
	}
	user, internal := SplitMetadata(raw)
	if len(user) != 1 || user["app-env"] != "prod" {
		t.Fatalf("unexpected user metadata: %#v", user)
	}
	if len(internal) != 2 || internal["oss-sha256"] != "abc123" || internal["oss-internal-tmp"] != "x" {
		t.Fatalf("unexpected internal metadata: %#v", internal)
	}

	merged := MergeUserMetadata(user, map[string]string{"owner": "team", "oss-sha256": "blocked"}, []string{"app-env"}, false)
	if len(merged) != 1 || merged["owner"] != "team" {
		t.Fatalf("unexpected merged metadata: %#v", merged)
	}

	replaced := MergeUserMetadata(user, map[string]string{"fresh": "1"}, nil, true)
	if len(replaced) != 1 || replaced["fresh"] != "1" {
		t.Fatalf("unexpected replaced metadata: %#v", replaced)
	}
}

func TestPrepareTransferMetadata(t *testing.T) {
	exp := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	sys := SystemMetadata{
		ContentType:  "application/json",
		CacheControl: "max-age=60",
		Expires:      &exp,
	}
	user := map[string]string{
		"app-env": "prod",
	}

	// skip: ContentType만 유지
	skipped, err := PrepareTransferMetadata("s3", sys, user, MetadataModeSkip)
	if err != nil {
		t.Fatalf("skip mode error: %v", err)
	}
	if skipped.System.ContentType != "application/json" || skipped.System.CacheControl != "" || len(skipped.Metadata) != 0 {
		t.Fatalf("unexpected skip result: %#v", skipped)
	}

	// strict: Azure는 Expires 미지원
	if _, err := PrepareTransferMetadata("azblob", sys, user, MetadataModeStrict); !errors.Is(err, ErrMetadataInvalid) {
		t.Fatalf("expected ErrMetadataInvalid for azblob Expires, got %v", err)
	}

	// best-effort: Azure는 Expires 제거 + 경고
	best, err := PrepareTransferMetadata("azblob", sys, user, MetadataModeBestEffort)
	if err != nil {
		t.Fatalf("best-effort error: %v", err)
	}
	if best.System.Expires != nil || len(best.Warnings) == 0 || best.Metadata["app-env"] != "prod" {
		t.Fatalf("unexpected best-effort result: %#v", best)
	}

	// 용량 한도 초과(S3 2048B)
	big := map[string]string{
		"a-small": "ok",
		"b-big":   strings.Repeat("x", 2100),
	}
	if _, err := PrepareTransferMetadata("s3", SystemMetadata{}, big, MetadataModeStrict); !errors.Is(err, ErrMetadataTooLarge) {
		t.Fatalf("expected ErrMetadataTooLarge, got %v", err)
	}
	trimmed, err := PrepareTransferMetadata("s3", SystemMetadata{}, big, MetadataModeBestEffort)
	if err != nil {
		t.Fatalf("best-effort trim error: %v", err)
	}
	if trimmed.Metadata["a-small"] != "ok" || trimmed.Metadata["b-big"] != "" || len(trimmed.Warnings) == 0 {
		t.Fatalf("unexpected trimmed result: %#v", trimmed)
	}

	// 한국어 값 인코딩 후 S3 2048B 한도 초과 검증
	bigUTF8 := map[string]string{
		"note": strings.Repeat("가", 300), // UTF-8 900B -> percent-encoded 2700B
	}
	if _, err := PrepareTransferMetadata("s3", SystemMetadata{}, bigUTF8, MetadataModeStrict); !errors.Is(err, ErrMetadataTooLarge) {
		t.Fatalf("expected ErrMetadataTooLarge for encoded UTF-8 value, got %v", err)
	}
}
