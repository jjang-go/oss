// Package secret은 macOS Keychain, Linux Secret Service, Windows Credential Manager를
// 단일 인터페이스로 감싸는 크로스플랫폼 비밀값 저장소다.
package secret

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

// DefaultService는 OS 키체인에 항목을 저장할 때 사용하는 기본 서비스 이름이다.
const DefaultService = "oss"

// ErrNotFound는 요청한 비밀값이 저장소나 환경 변수에 존재하지 않을 때 반환한다.
var ErrNotFound = errors.New("secret: not found")

// Store는 OS 키체인 및 테스트용 인메모리 구현이 만족하는 비밀값 저장소 인터페이스다.
type Store interface {
	Get(service, account string) (string, error)
	Set(service, account, value string) error
	Delete(service, account string) error
}

// OSKeyring은 github.com/zalando/go-keyring으로 macOS·Linux·Windows OS 키체인에 접근한다.
type OSKeyring struct{}

// Get은 OS 키체인에서 비밀값을 조회한다.
func (OSKeyring) Get(service, account string) (string, error) {
	if service == "" {
		service = DefaultService
	}
	v, err := keyring.Get(service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", fmt.Errorf("%w: keyring://%s/%s", ErrNotFound, service, account)
	}
	if err != nil {
		return "", fmt.Errorf("secret: keyring get failed: %w", err)
	}
	return v, nil
}

// Set은 OS 키체인에 비밀값을 저장한다.
func (OSKeyring) Set(service, account, value string) error {
	if service == "" {
		service = DefaultService
	}
	if account == "" {
		return errors.New("secret: account name cannot be empty")
	}
	if err := keyring.Set(service, account, value); err != nil {
		return fmt.Errorf("secret: keyring set failed: %w", err)
	}
	return nil
}

// Delete는 OS 키체인에서 비밀값을 삭제한다.
func (OSKeyring) Delete(service, account string) error {
	if service == "" {
		service = DefaultService
	}
	err := keyring.Delete(service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("%w: keyring://%s/%s", ErrNotFound, service, account)
	}
	if err != nil {
		return fmt.Errorf("secret: keyring delete failed: %w", err)
	}
	return nil
}

// MemoryStore는 테스트와 헤드리스 환경을 위한 스레드 안전한 인메모리 비밀값 저장소다.
type MemoryStore struct {
	mu   sync.RWMutex
	data map[string]string
}

// NewMemoryStore는 새 인메모리 비밀값 저장소를 생성한다.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{data: make(map[string]string)}
}

func memKey(service, account string) string {
	if service == "" {
		service = DefaultService
	}
	return service + "\x00" + account
}

// Get은 메모리에 저장된 비밀값을 반환한다.
func (m *MemoryStore) Get(service, account string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[memKey(service, account)]
	if !ok {
		return "", fmt.Errorf("%w: keyring://%s/%s", ErrNotFound, service, account)
	}
	return v, nil
}

// Set은 메모리에 비밀값을 저장한다.
func (m *MemoryStore) Set(service, account, value string) error {
	if account == "" {
		return errors.New("secret: account name cannot be empty")
	}
	m.mu.Lock()
	m.data[memKey(service, account)] = value
	m.mu.Unlock()
	return nil
}

// Delete는 메모리에서 비밀값을 삭제한다.
func (m *MemoryStore) Delete(service, account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := memKey(service, account)
	if _, ok := m.data[k]; !ok {
		return fmt.Errorf("%w: keyring://%s/%s", ErrNotFound, service, account)
	}
	delete(m.data, k)
	return nil
}

// ParseKeyringRef는 "keyring://<service>/<account>" 또는 "keyring://<account>" 참조를 파싱한다.
func ParseKeyringRef(ref string) (service, account string, ok bool) {
	const prefix = "keyring://"
	if !strings.HasPrefix(ref, prefix) {
		return "", "", false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(ref, prefix))
	if rest == "" {
		return "", "", false
	}
	if idx := strings.Index(rest, "/"); idx >= 0 {
		svc := strings.TrimSpace(rest[:idx])
		acc := strings.TrimSpace(rest[idx+1:])
		if acc == "" {
			return "", "", false
		}
		if svc == "" {
			svc = DefaultService
		}
		return svc, acc, true
	}
	return DefaultService, rest, true
}

// ResolveRef는 "env://VAR" 또는 "keyring://..." 참조 문자열을 실제 비밀값으로 해석한다.
// 참조 접두어가 없으면 원문을 그대로 반환한다.
func ResolveRef(ref string, store Store) (string, error) {
	if strings.HasPrefix(ref, "env://") {
		envName := strings.TrimSpace(strings.TrimPrefix(ref, "env://"))
		if envName == "" {
			return "", errors.New("secret: empty env:// reference")
		}
		val, ok := os.LookupEnv(envName)
		if !ok || val == "" {
			return "", fmt.Errorf("%w: env://%s", ErrNotFound, envName)
		}
		return val, nil
	}
	if svc, acc, ok := ParseKeyringRef(ref); ok {
		if store == nil {
			store = OSKeyring{}
		}
		return store.Get(svc, acc)
	}
	return ref, nil
}
