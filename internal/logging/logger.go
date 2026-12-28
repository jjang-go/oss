// Package logging은 uber-go/zap 기반 구조화 로거 생성과 pkg/ossfs.Logger 어댑터를 제공한다.
package logging

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/jjang-go/oss/pkg/ossfs"
)

// New는 stderr로 영문 구조화 로그를 출력하는 zap 로거를 생성한다.
// verbose가 true면 Debug 레벨, false면 Warn 레벨로 기록한다.
func New(verbose bool) (*zap.Logger, error) {
	cfg := zap.NewProductionConfig()
	cfg.Encoding = "console"
	cfg.OutputPaths = []string{"stderr"}
	cfg.ErrorOutputPaths = []string{"stderr"}
	cfg.EncoderConfig.EncodeTime = zapcore.ISO8601TimeEncoder
	cfg.EncoderConfig.EncodeLevel = zapcore.CapitalLevelEncoder
	cfg.DisableCaller = !verbose
	cfg.DisableStacktrace = true

	if verbose {
		cfg.Level = zap.NewAtomicLevelAt(zap.DebugLevel)
	} else {
		cfg.Level = zap.NewAtomicLevelAt(zap.WarnLevel)
	}

	logger, err := cfg.Build()
	if err != nil {
		return nil, fmt.Errorf("logging: failed to build zap logger: %w", err)
	}
	return logger, nil
}

type ossfsAdapter struct {
	logger *zap.Logger
}

// NewOSSFSAdapter는 *zap.Logger를 ossfs.Logger 인터페이스로 감싸 반환한다.
func NewOSSFSAdapter(l *zap.Logger) ossfs.Logger {
	if l == nil {
		return ossfs.NopLogger{}
	}
	return &ossfsAdapter{logger: l}
}

func (a *ossfsAdapter) Debug(msg string, fields ...ossfs.Field) {
	a.logger.Debug(msg, toZapFields(fields)...)
}

func (a *ossfsAdapter) Info(msg string, fields ...ossfs.Field) {
	a.logger.Info(msg, toZapFields(fields)...)
}

func (a *ossfsAdapter) Warn(msg string, fields ...ossfs.Field) {
	a.logger.Warn(msg, toZapFields(fields)...)
}

func (a *ossfsAdapter) Error(msg string, fields ...ossfs.Field) {
	a.logger.Error(msg, toZapFields(fields)...)
}

func toZapFields(fields []ossfs.Field) []zap.Field {
	if len(fields) == 0 {
		return nil
	}
	out := make([]zap.Field, 0, len(fields))
	for _, f := range fields {
		switch v := f.Value.(type) {
		case string:
			out = append(out, zap.String(f.Key, v))
		case int:
			out = append(out, zap.Int(f.Key, v))
		case int64:
			out = append(out, zap.Int64(f.Key, v))
		case time.Duration:
			out = append(out, zap.Duration(f.Key, v))
		case error:
			if v != nil {
				out = append(out, zap.NamedError(f.Key, v))
			}
		default:
			out = append(out, zap.Any(f.Key, v))
		}
	}
	return out
}
