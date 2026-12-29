# 기능 명세: Phase 7 Google Cloud Storage 드라이버

- 상태: 완료
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

AWS S3와 Azure Blob에 이어 Google Cloud Storage(GCS)를 단일 공용 인터페이스(`pkg/ossfs`)로 지원해야 한다. 또한 타 CSP에서 GCS로 대규모 데이터를 옮길 때 로컬 중계를 없애기 위해 GCP Storage Transfer Service(STS) 기반 매니지드 Pull 어댑터를 Phase 5 배치 인터페이스에 연결해야 한다.

## 사용자 시나리오 (필수)

### 시나리오 1 - GCS 기본 CRUD 및 서버사이드 복사·V4 Signed URL (P1)

사용자는 기존 CLI·TUI·웹·데스크톱·마운트 명령 그대로 GCS 버킷을 탐색하고 증분 업로드·다운로드·삭제·서버사이드 복사를 수행한다.

**우선순위 이유:** GCS 드라이버의 기본 관리 기능이다.

**독립 검증 방법:** `fake-gcs-server` Docker 에뮬레이터 기반 통합 테스트와 단위 테스트로 검증한다.

**수용 시나리오:**

1. **Given** GCS 프로파일이 설정돼 있을 때, **When** 목록 조회·업로드·메타데이터 확인·다운로드·삭제를 실행하면, **Then** 공통 체크섬 비교로 변경된 파일만 전송된다.
2. **Given** 동일 GCS 내 객체 복사나 사전 서명 URL 요청 시, **When** 서버사이드 복사와 V4 Signed URL 발급을 호출하면, **Then** 로컬 본문 전송 없이 처리된다.

### 시나리오 2 - GCP Storage Transfer Service(STS) 매니지드 Pull 연동 (P1)

사용자는 AWS S3 또는 Azure Blob에서 GCS로 대용량 데이터를 이전할 때 로컬 네트워크 중계 없이 GCP 백본으로 끌어온다.

**우선순위 이유:** STS는 GCS를 목적지로 하는 Pull 전용 관리형 서비스로, Phase 5의 목적지 Pull 우선 라우팅과 정확히 맞물린다.

**독립 검증 방법:** STS API 모의 서버 기반 단위 테스트로 Pull 방향 우선 선택, Prefix/Glob 필터 전달, Manifest CSV 임시 업로드·자동 삭제, 소량 전송 임계치 폴백을 검증한다.

**수용 시나리오:**

1. **Given** 목적지가 GCS이고 출발지가 AWS S3 또는 Azure Blob이며 전송량이 임계치 이상일 때, **When** 자동 모드로 마이그레이션을 실행하면, **Then** STS Pull 배치 프로바이더가 선택된다.
2. **Given** 사용자가 명시적 키 목록으로 부분 마이그레이션을 요청했을 때, **When** STS 배치 작업을 실행하면, **Then** 임시 CSV 매니페스트가 GCS 버킷에 업로드되고 작업 종료 후 성공·실패와 무관하게 삭제된다.
3. **Given** 출발지가 GCS이고 목적지가 타 CSP일 때, **When** 마이그레이션을 실행하면, **Then** STS는 Export(Push)를 지원하지 않으므로 선택되지 않고 타깃 Pull(`url-pull` 등) 또는 스트리밍 전략으로 넘어간다.

### 시나리오 3 - 크로스플랫폼 GCS 인증 지원 (P1)

사용자는 macOS, Linux, Windows에서 평문 키 파일 노출 없이 GCS에 인증한다.

**우선순위 이유:** 기존 S3·Azure와 일관된 CSP 네이티브 우선 인증 경험을 제공해야 한다.

**독립 검증 방법:** ADC 및 서비스 계정 키 참조 설정 테스트로 검증한다.

**수용 시나리오:**

1. **Given** `auth_mode: native`로 설정했을 때, **When** Application Default Credentials가 구성돼 있으면, **Then** 정적 키 없이 버킷에 접근한다.
2. **Given** 서비스 계정 JSON을 사용할 때, **When** 환경 변수나 OS 키체인 참조를 지정하면, **Then** 설정 파일에 평문 비밀값이 저장되지 않는다.

### 엣지 케이스

- GCS는 S3 멀티파트 ETag 대신 MD5/CRC32C/커스텀 SHA-256 메타데이터를 활용하므로 공통 비교 전략에서 누락 없이 매핑한다.
- STS 매니페스트 CSV 내부에는 와일드카드가 허용되지 않으므로 정확한 상대 객체 경로만 기록한다.
- `fake-gcs-server`가 지원하지 않는 STS API 호출은 실제 계정 제공 전까지 모의 HTTP 테스트로 검증하고, 환경 변수 오버라이드로 실 계정 전환이 가능하게 구성한다.

## 요구사항 (필수)

- **FR-001**: `gcs` 드라이버는 공통 저장소, 서버사이드 복사, 사전 서명 URL(V4 Signed URL) 능력을 구현해야 한다.
- **FR-002**: GCP Storage Transfer Service 어댑터는 Phase 5 배치 매니지드 프로바이더 계약을 구현하고 `DirectionPull`, Prefix, Manifest CSV 지원을 선언해야 한다(Glob 패턴은 STS 매니페스트 와일드카드 미지원 제약에 따라 엔진이 정확한 상대 경로 CSV 매니페스트로 변환해 전달).
- **FR-003**: GCS 인증은 Application Default Credentials(`native`), 서비스 계정 키 파일 경로/환경 변수/OS 키체인 참조를 지원해야 한다.
- **FR-004**: `pkg/ossfs` 루트 패키지의 표준 라이브러리 단독 의존성을 유지해야 한다.
- **FR-005**: `fake-gcs-server` Docker 에뮬레이터 기반 통합 테스트를 제공해야 한다.

## 성공 기준 (필수)

- **SC-001**: `fake-gcs-server` 통합 테스트에서 업로드·다운로드·증분 스킵·서버사이드 복사가 모두 통과한다.
- **SC-002**: STS 모의 서버 테스트에서 Pull 우선 선택, Manifest CSV 생성·정리, 소량 전송 임계치 폴백, Push 방향 미선택이 모두 통과한다.
- **SC-003**: 3개 OS(macOS, Linux, Windows) 크로스 컴파일과 `go test -race ./...`가 통과한다.

## 가정

- Phase 6(Azure) PR 병합 후 최신 `main`에서 단독 브랜치·단독 PR로 구현한다.
- GCS는 `gcs` 드라이버, STS 배치 어댑터는 `internal/migrate/sts`(또는 동등한 내부 어댑터 패키지)로 분리해 `pkg/ossfs` 경계를 지킨다.

## 비목표

- GCS를 출발지로 하는 STS Export(GCS STS가 지원하지 않는 기능).
- 이벤트 기반 지속 복제(SQS/Azure Queue/Pub/Sub) 스케줄러 데몬.

## 변경 범위

- **수정해도 되는 곳:** `pkg/ossfs/driver/gcs/`, `internal/migrate/`(STS 어댑터), `internal/config/`(필요 시 GCS 인증 필드 확장), `cmd/oss/`(드라이버·어댑터 등록), `internal/app/`, `test/integration/`, `ARCHITECTURE.md`, `README.md`, `docs/ROADMAP.md`, `docs/specs/phase7-gcp-gcs.md`
- **건드리면 안 되는 곳:** `pkg/ossfs` 루트 패키지의 표준 라이브러리 단독 의존성, 기존 `driver/s3` 및 `driver/azblob` 동작
- **종료 조건:** `fake-gcs-server` 통합 테스트, STS 모의 테스트, 단위 테스트, `go vet ./...`, `go test -race ./...`, 3개 OS 크로스 빌드 통과
