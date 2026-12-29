# 기능 명세: Phase 6 Microsoft Azure Blob Storage 드라이버

- 상태: 계획
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

현재 프로젝트는 AWS S3와 S3 호환 스토리지만 지원한다. Azure Blob Storage를 단일 공용 인터페이스(`pkg/ossfs`) 아래에서 다루고, S3나 타 스토리지에서 Azure로 옮길 때 로컬 중계 없이 Azure 스토리지 서버가 직접 끌어오는 `Put Blob/Block From URL` 무중계 Pull 경로를 활성화할 수 있어야 한다.

## 사용자 시나리오 (필수)

### 시나리오 1 - Azure Blob 기본 CRUD 및 Block Blob 멀티파트 전송 (P1)

사용자는 기존 CLI·TUI·웹·데스크톱·마운트 명령 그대로 Azure Blob 컨테이너를 탐색하고 파일을 증분 업로드·다운로드·삭제한다.

**우선순위 이유:** Azure 드라이버의 핵심 사용 흐름이다.

**독립 검증 방법:** Azurite 로컬 에뮬레이터 기반 통합 테스트와 드라이버 단위 테스트로 검증한다.

**수용 시나리오:**

1. **Given** Azure 프로파일이 설정돼 있을 때, **When** 목록 조회·업로드·메타데이터 확인·다운로드·삭제를 실행하면, **Then** 공통 체크섬 비교로 변경된 파일만 전송된다.
2. **Given** 대용량 파일을 업로드하거나 병렬 멀티파트로 이전할 때, **When** Block Blob 스테이징과 커밋을 수행하면, **Then** 최종 바이트 무결성과 메타데이터가 원본과 일치한다.

### 시나리오 2 - Azure 무중계 원격 URL Pull 마이그레이션 (P1)

사용자는 AWS S3 또는 S3 호환 스토리지에서 Azure Blob으로 객체를 이전할 때 로컬 네트워크 대역폭을 거치지 않고 직접 전송한다.

**우선순위 이유:** Phase 5에서 정의한 원격 URL Pull 계약을 실제 CSP에 연결하는 핵심 가치다.

**독립 검증 방법:** Azurite 및 S3 호환 소스 간 마이그레이션 통합 테스트 또는 HTTP 스텁 테스트로 `CopyFromURL` 호출 경로와 로컬 본문 조회 0회를 검증한다.

**수용 시나리오:**

1. **Given** 소스가 사전 서명 URL 발급을 지원하고 목적지가 Azure Blob일 때, **When** `oss migrate`를 자동 모드로 실행하면, **Then** `url-pull` 전략이 선택되고 로컬 본문 다운로드 없이 Azure 서버가 소스 URL에서 직접 복사한다.

### 시나리오 3 - 크로스플랫폼 Azure 인증 지원 (P1)

사용자는 macOS, Linux, Windows에서 평문 키 저장 없이 Azure 환경에 안전하게 인증한다.

**우선순위 이유:** 기존 S3의 CSP 네이티브 우선 인증 원칙을 Azure에도 동일하게 적용해야 한다.

**독립 검증 방법:** 각 인증 모드별 설정 해석 단위 테스트와 빈 자격 증명 오류 검증 테스트로 확인한다.

**수용 시나리오:**

1. **Given** `auth_mode: native`로 설정했을 때, **When** Azure 기본 자격 증명 체인(CLI 로그인, Managed Identity, 환경 변수)이 존재하면, **Then** 정적 키 없이 컨테이너에 접근한다.
2. **Given** Connection String, Account Key, SAS 토큰을 사용할 때, **When** 환경 변수 참조(`*_env`)나 OS 키체인 참조(`secret_ref`)를 지정하면, **Then** 설정 파일에 평문 비밀값이 저장되지 않는다.

### 엣지 케이스

- Azure ETag 형식(따옴표 포함, 비-MD5 값)은 공통 정규화 규칙을 따르고 SHA-256 메타데이터(`oss-sha256`)와 Content-MD5를 함께 관리한다.
- 대용량 URL Pull에서 단일 `Put Blob From URL` 한도를 초과하는 객체는 `Put Block From URL` + `Commit Block List` 경로로 안전하게 처리한다.
- 컨테이너가 없거나 권한이 없을 때 영문 오류 메시지와 적절한 공통 센티넬 오류로 매핑한다.

## 요구사항 (필수)

- **FR-001**: `azblob` 드라이버는 공통 저장소, 멀티파트 업로드, 사전 서명 URL(SAS), 원격 URL 직접 복사, 일괄 삭제 능력을 구현해야 한다.
- **FR-002**: Azure 인증은 기본 자격 증명 체인(`native`), Connection String, Account Key, SAS 토큰을 지원하고 OS 키체인·환경 변수 참조를 통해 평문 노출을 막아야 한다.
- **FR-003**: `pkg/ossfs` 코어 패키지의 표준 라이브러리 단독 의존성을 깨지 않아야 한다(외부 Azure SDK 의존성은 드라이버 하위 패키지에만 격리).
- **FR-004**: S3 → Azure 무중계 `url-pull` 경로가 Phase 5 마이그레이션 엔진과 코어 수정 없이 연결돼야 한다.
- **FR-005**: Azurite Docker 에뮬레이터 기반 통합 테스트를 제공해야 한다.

## 성공 기준 (필수)

- **SC-001**: Azurite 통합 테스트에서 업로드·다운로드·증분 스킵·Block 멀티파트가 모두 통과한다.
- **SC-002**: S3(또는 스텁) → Azure `url-pull` 마이그레이션 시 로컬 본문 다운로드 호출이 0회다.
- **SC-003**: 3개 OS(macOS, Linux, Windows) 크로스 컴파일과 `go test -race ./...`가 통과한다.

## 가정

- Phase 5 PR 병합 후 최신 `main`에서 단독 브랜치·단독 PR로 구현한다.
- 실제 Azure 계정이 제공되기 전까지는 Azurite 에뮬레이터로 통합 검증하고, 환경 변수 오버라이드로 실 계정 전환이 가능하게 구성한다.

## 비목표

- Google Cloud Storage 드라이버 및 Storage Transfer Service 어댑터(Phase 7 단독 PR).
- Azure Data Factory / Azure Storage Mover 파이프라인 관리 기능.

## 변경 범위

- **수정해도 되는 곳:** `pkg/ossfs/driver/azblob/`, `internal/config/`(필요 시 Azure 인증 필드 확장), `cmd/oss/`(드라이버 등록), `internal/app/`, `test/integration/`, `ARCHITECTURE.md`, `README.md`, `docs/ROADMAP.md`, `docs/specs/phase6-azure-blob.md`
- **건드리면 안 되는 곳:** `pkg/ossfs` 루트 패키지의 표준 라이브러리 단독 의존성, 기존 `driver/s3` 동작
- **종료 조건:** Azurite 통합 테스트, 단위 테스트, `go vet ./...`, `go test -race ./...`, 3개 OS 크로스 빌드 통과
