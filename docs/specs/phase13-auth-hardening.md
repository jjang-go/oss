# 기능 명세: Phase 13 인증·설정 보안 강화

- 상태: 완료
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

Phase 1 초기 스캐폴딩의 `access_key`, `secret_key`, `session_token` 평문 YAML 필드가 하위 호환 때문에 남아 있어, 사용자가 설정 파일에 비밀키를 직접 적도록 오해할 수 있다. AWS·Azure·GCP는 각 CSP 네이티브 인증을 기본값으로 강제하고, S3 호환 등은 OS 키체인(`keyring://`) 또는 환경 변수(`*_env`) 참조만 허용하도록 보안을 일원화해야 한다.

## 사용자 시나리오 (필수)

### 시나리오 1 - 설정 파일 평문 비밀 차단 (P1)

1. **Given** `oss.yaml` 프로파일에 평문 `secret_key` 또는 `session_token`이 들어 있을 때, **When** `config.Load`를 기본 옵션으로 호출하면, **Then** `ErrPlaintextSecretInConfig` 오류로 거부하고 `native`/`keyring://`/`*_env` 사용을 안내한다.
2. **Given** 레거시·테스트 환경에서 `OSS_ALLOW_PLAINTEXT_SECRETS=1` 또는 `LoadOptions{AllowPlaintextSecrets: true}`를 명시할 때, **When** 설정 파일을 로드하면, **Then** 기존과 동일하게 로드되고 `Masked()`가 비밀값을 가린다.

### 시나리오 2 - CSP 네이티브 기본값 및 `oss auth check` 점검 (P1)

1. **Given** `s3`/`azblob`/`gcs` 프로파일에 `auth_mode`가 비어 있을 때, **When** 설정을 로드하면, **Then** 자동으로 `auth_mode: native`로 정규화된다.
2. **Given** 사용자가 `oss auth check --all` 또는 `oss auth check <profile> --strict`를 실행할 때, **When** 로컬 CSP 자격 증명 파일·환경 변수가 없으면, **Then** CSP별 로그인 명령(`aws sso login`, `az login`, `gcloud auth application-default login`)을 안내하고 `--strict`에서는 오류 코드를 반환한다.

## 요구사항 (필수)

- **FR-001**: `config.Load`에서 `oss.yaml` 평문 `secret_key`/`session_token`을 기본적으로 거부하고, 명시적 opt-in(`OSS_ALLOW_PLAINTEXT_SECRETS=1` 또는 `LoadOptions.AllowPlaintextSecrets`)으로만 허용해야 한다.
- **FR-002**: AWS(`s3`), Azure(`azblob`), GCP(`gcs`) 프로파일에서 `auth_mode`가 비어 있고 비밀 참조가 없으면 자동으로 `native`로 결정해야 한다.
- **FR-003**: `oss auth check`는 `--all`, `--strict` 플래그와 각 CSP 네이티브 인증 상태 점검 및 로그인 안내를 제공해야 한다.
- **FR-004**: `README.md`와 설정 예시를 평문 키 없는 형태로 유지하고 보안 정책을 명시해야 한다.

## 성공 기준 (필수)

- **SC-001**: 평문 비밀이 담긴 YAML은 기본 `config.Load`에서 `ErrPlaintextSecretInConfig`로 거부된다.
- **SC-002**: `s3`/`azblob`/`gcs` 프로파일의 `EffectiveAuthMode()` 기본값은 `native`이며 `ToDriverConfig()`에도 동일하게 반영된다.
- **SC-003**: `ProbeNativeAuth`와 `oss auth check --all/--strict`가 비밀 파일 원문을 읽지 않고도 준비 상태와 로그인 명령을 정확히 보고한다.
- **SC-004**: `go vet ./...`, `go test -race ./...`, 3개 OS 크로스 컴파일이 모두 통과한다.

## 가정

- Phase 12 PR #14 병합 후 단독 브랜치·단독 PR로 구현한다.

## 변경 범위

- **수정해도 되는 곳:** `internal/config/`, `cmd/oss/cmd/auth.go`, `cmd/oss/cmd/cli_test.go`, `internal/i18n/locales/`, `ARCHITECTURE.md`, `README.md`, `docs/ROADMAP.md`, `docs/specs/phase13-auth-hardening.md`
- **건드리면 안 되는 곳:** `pkg/ossfs` 루트 패키지의 표준 라이브러리 단독 의존성, `docs/local/`
- **종료 조건:** `go vet ./...`, `go test -race ./...`, 3개 OS 크로스 빌드 통과
