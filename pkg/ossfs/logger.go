package ossfs

import "time"

// Field는 구조화 로거에 전달하는 단일 키-값 필드다.
// pkg/ossfs는 표준 라이브러리만 사용하도록 유지하기 위해 zap 등 외부 로거 타입 대신 이 타입을 쓴다.
type Field struct {
	Key   string
	Value any
}

// String은 문자열 로깅 필드를 만든다.
func String(key, val string) Field {
	return Field{Key: key, Value: val}
}

// Int는 정수 로깅 필드를 만든다.
func Int(key string, val int) Field {
	return Field{Key: key, Value: val}
}

// Int64는 64비트 정수 로깅 필드를 만든다.
func Int64(key string, val int64) Field {
	return Field{Key: key, Value: val}
}

// Duration은 소요 시간 로깅 필드를 만든다.
func Duration(key string, val time.Duration) Field {
	return Field{Key: key, Value: val}
}

// Err는 오류 로깅 필드를 만든다.
func Err(err error) Field {
	return Field{Key: "error", Value: err}
}

// Logger는 pkg/ossfs 미들웨어가 사용하는 최소 구조화 로깅 인터페이스다.
// 호출 측(internal/logging 등)에서 zap 어댑터를 주입해 사용한다.
type Logger interface {
	Debug(msg string, fields ...Field)
	Info(msg string, fields ...Field)
	Warn(msg string, fields ...Field)
	Error(msg string, fields ...Field)
}

// NopLogger는 아무 로그도 기록하지 않는 기본 로거다.
type NopLogger struct{}

func (NopLogger) Debug(string, ...Field) {}
func (NopLogger) Info(string, ...Field)  {}
func (NopLogger) Warn(string, ...Field)  {}
func (NopLogger) Error(string, ...Field) {}
