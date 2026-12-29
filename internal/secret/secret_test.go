package secret_test

import (
	"errors"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/jjang-go/oss/internal/secret"
)

func TestParseKeyringRefAndResolveRef(t *testing.T) {
	svc, acc, ok := secret.ParseKeyringRef("keyring://oss/r2-prod")
	if !ok || svc != "oss" || acc != "r2-prod" {
		t.Fatalf("unexpected parse result: svc=%q acc=%q ok=%v", svc, acc, ok)
	}
	svc, acc, ok = secret.ParseKeyringRef("keyring://minio")
	if !ok || svc != secret.DefaultService || acc != "minio" {
		t.Fatalf("expected default service: svc=%q acc=%q ok=%v", svc, acc, ok)
	}
	if _, _, ok := secret.ParseKeyringRef("plain-text"); ok {
		t.Fatalf("plain text must not match keyring://")
	}

	mem := secret.NewMemoryStore()
	if err := mem.Set("oss", "r2", "mock-r2-secret"); err != nil {
		t.Fatal(err)
	}
	val, err := secret.ResolveRef("keyring://oss/r2", mem)
	if err != nil || val != "mock-r2-secret" {
		t.Fatalf("keyring resolve failed: val=%q err=%v", val, err)
	}
	if _, err := secret.ResolveRef("keyring://oss/missing", mem); !errors.Is(err, secret.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	t.Setenv("TEST_OSS_SECRET", "env-secret-val")
	val, err = secret.ResolveRef("env://TEST_OSS_SECRET", mem)
	if err != nil || val != "env-secret-val" {
		t.Fatalf("env resolve failed: val=%q err=%v", val, err)
	}
	if _, err := secret.ResolveRef("env://TEST_OSS_SECRET_UNSET", mem); !errors.Is(err, secret.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unset env, got %v", err)
	}

	// 평문은 그대로 반환
	val, err = secret.ResolveRef("raw-value", mem)
	if err != nil || val != "raw-value" {
		t.Fatalf("plain value mismatch: val=%q err=%v", val, err)
	}
}

func TestOSKeyringWithMock(t *testing.T) {
	// 실제 OS 키체인을 건드리지 않도록 MockInit을 사용한다.
	keyring.MockInit()
	kr := secret.OSKeyring{}

	if err := kr.Set("oss", "dev", "top-secret"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	got, err := kr.Get("oss", "dev")
	if err != nil || got != "top-secret" {
		t.Fatalf("Get failed: got=%q err=%v", got, err)
	}
	if err := kr.Delete("oss", "dev"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := kr.Get("oss", "dev"); !errors.Is(err, secret.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
