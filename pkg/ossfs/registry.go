package ossfs

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// AuthConfig는 CSP별 인증 방식과 자격 증명을 전달하는 공통 구조체다.
type AuthConfig struct {
	// Mode는 "native"(기본), "env", "keyring", "static" 중 하나다.
	Mode string
	// Profile은 AWS 공유 설정/SSO 프로파일(~/.aws/config) 등 CSP 네이티브 프로파일 이름이다.
	Profile      string
	AccessKey    string
	SecretKey    string
	SessionToken string
	// Extra는 향후 GCP(credentials_file), Azure(sas_token) 등 CSP 전용 인증 옵션을 담는다.
	Extra map[string]any
}

// DriverConfig는 드라이버 팩토리에 전달되는 공통 연결 설정이다.
type DriverConfig struct {
	Driver                 string
	Bucket                 string
	Region                 string
	Endpoint               string
	Auth                   AuthConfig
	AccessKey              string
	SecretKey              string
	SessionToken           string
	UsePathStyle           bool
	DisableDefaultChecksum bool
	PartSize               int64
	// Extra는 특정 드라이버에만 필요한 확장 옵션을 담는다.
	Extra map[string]any
}

// DriverFactory는 DriverConfig를 받아 Store 인스턴스를 생성하는 팩토리 함수다.
type DriverFactory func(ctx context.Context, cfg DriverConfig) (Store, error)

var (
	registryMu sync.RWMutex
	registry   = make(map[string]DriverFactory)
)

// Register는 이름으로 드라이버 팩토리를 레지스트리에 등록한다.
// 일반적으로 각 드라이버 패키지의 init() 함수에서 호출한다.
func Register(name string, factory DriverFactory) {
	if name == "" {
		panic("ossfs: driver name cannot be empty")
	}
	if factory == nil {
		panic("ossfs: driver factory cannot be nil")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	registry[name] = factory
}

// Open은 cfg.Driver에 해당하는 팩토리를 찾아 Store를 연다.
func Open(ctx context.Context, cfg DriverConfig) (Store, error) {
	registryMu.RLock()
	factory, ok := registry[cfg.Driver]
	registryMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrDriverNotFound, cfg.Driver)
	}
	return factory(ctx, cfg)
}

// Drivers는 현재 등록된 드라이버 이름을 정렬된 슬라이스로 반환한다.
func Drivers() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
