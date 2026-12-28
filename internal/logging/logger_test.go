package logging_test

import (
	"errors"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/jjang-go/oss/internal/logging"
	"github.com/jjang-go/oss/pkg/ossfs"
)

func TestNewAndOSSFSAdapter(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	zl := zap.New(core)
	adapter := logging.NewOSSFSAdapter(zl)

	adapter.Debug("ossfs operation completed",
		ossfs.String("op", "put"),
		ossfs.String("key", "docs/a.txt"),
		ossfs.Duration("duration", 12*time.Millisecond),
	)
	adapter.Error("ossfs operation failed",
		ossfs.String("op", "get"),
		ossfs.Err(errors.New("network timeout")),
	)

	entries := logs.All()
	if len(entries) != 2 {
		t.Fatalf("expected 2 log entries, got %d", len(entries))
	}
	if entries[0].Message != "ossfs operation completed" {
		t.Fatalf("unexpected first message: %q", entries[0].Message)
	}
	ctxMap := entries[0].ContextMap()
	if ctxMap["op"] != "put" || ctxMap["key"] != "docs/a.txt" {
		t.Fatalf("unexpected fields: %+v", ctxMap)
	}
	if entries[1].ContextMap()["error"] != "network timeout" {
		t.Fatalf("expected error field, got %+v", entries[1].ContextMap())
	}

	built, err := logging.New(true)
	if err != nil {
		t.Fatalf("logging.New failed: %v", err)
	}
	_ = built.Sync()
}
