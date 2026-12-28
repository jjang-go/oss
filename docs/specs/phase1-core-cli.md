# 기능 명세: Phase 1 공용 FS 코어 및 CLI (MVP)

- 상태: 완료
- 작성일: 2026-12-28
- 관련 이슈: 없음

## 문제 (필수)

AWS S3와 S3 호환 스토리지(MinIO, Cloudflare R2, Garage, RustFS 등)를 함께 다루면 SDK 옵션 차이, 자동 체크섬 헤더 비호환(501 오류), 멀티파트/KMS ETag 불일치로 인해 중복 전송과 재작성이 반복된다. CLI, TUI, 웹, 데스크톱, 마운트가 각각 스토리지 클라이언트를 직접 감싸지 않도록, 외부에서도 재사용할 수 있는 독립적인 공용 패키지(`pkg/ossfs`)와 최소 데이터 이동 동기화, 기본 CLI를 먼저 마련한다.

## 사용자 시나리오 (필수)

### 시나리오 1 - 공용 패키지(`pkg/ossfs`)로 S3 및 S3 호환 스토리지 다루기 (P1)

개발자는 CLI나 웹 프레임워크에 의존하지 않는 `pkg/ossfs` 패키지 하나만 임포트해 AWS S3, S3 호환 스토리지, 메모리 저장소를 같은 인터페이스로 조회·업로드·다운로드·삭제하고, 필요하면 Go 표준 `io/fs.FS`로 감싸 읽을 수 있다.

**우선순위 이유:** 이후 Phase 2~4와 외부 재사용의 기반이 되는 핵심 계약이다.

**독립 검증 방법:** 메모리 드라이버와 `httptest` S3 스텁 서버를 상대로 `pkg/ossfs` 단위 테스트와 `io/fs` 호환 테스트를 실행해 검증한다.

**수용 시나리오:**

1. **Given** 드라이버가 등록되어 있고 설정이 준비된 상태에서, **When** `ossfs.Open(ctx, cfg)`로 `Store`를 열고 `Put`, `Stat`, `List`, `Get`, `Delete`를 호출하면, **Then** AWS S3와 S3 호환, 메모리 저장소가 동일한 반환 계약과 오류 센티넬(`ErrNotFound`, `ErrChecksumMismatch` 등)로 동작한다.
2. **Given** `WithLogging`, `WithRetry`, `WithProgress` 미들웨어로 감싼 `Store`에서, **When** `AsServerSideCopier`, `AsBatchDeleter`, `AsPresigner`를 호출하면, **Then** 래핑 체인을 따라 내려가 선택 기능을 그대로 사용할 수 있다.
3. **Given** 객체가 저장된 `Store`에서, **When** `ossfs.AsIOFS(ctx, store, prefix)`로 변환해 `fs.ReadFile`, `fs.ReadDir`, `fs.Stat`을 호출하면, **Then** Go 표준 `io/fs.FS` 규약대로 동작하고 없는 키는 `fs.ErrNotExist`를 반환한다.
4. **Given** `s3-compat` 드라이버 설정이 주어진 상태에서, **When** 객체를 업로드하면, **Then** 기본 경로 스타일 주소 지정(`UsePathStyle`)과 필수 시 체크섬 계산(`RequestChecksumCalculationWhenRequired`) 옵션이 적용되어 비호환 501 오류를 피한다.

### 시나리오 2 - 체크섬/ETag 기반 최소 데이터 이동 동기화 (P2)

사용자는 로컬 파일 또는 디렉터리를 원격 스토리지와 양방향으로 동기화할 때, 내용이 동일한 파일은 건너뛰어 전송량과 시간을 최소화하고, 전송된 파일의 무결성을 검증한다.

**우선순위 이유:** 대용량 파일과 반복 동기화에서 네트워크 비용과 시간을 줄이는 핵심 차별 기능이다.

**독립 검증 방법:** 동일 디렉터리를 두 번 연속 동기화해 두 번째 실행의 전송 바이트가 0이고 `BytesSaved`가 파일 크기 합계와 일치하는지 확인하며, 멀티파트 ETag 및 KMS 시뮬레이션 객체(비-MD5 ETag + `oss-sha256` 메타데이터) 스킵, 손상된 다운로드 차단을 테스트로 검증한다.

**수용 시나리오:**

1. **Given** 로컬과 원격에 동일한 파일이 존재하고 단일 파트 MD5 ETag가 일치할 때, **When** `UploadDir` 또는 `DownloadDir`을 실행하면, **Then** 해당 파일을 다시 전송하지 않고 `skip`으로 기록하며 `BytesSaved`에 크기를 누적한다.
2. **Given** 멀티파트로 업로드된 파일 또는 KMS로 암호화된 객체(`oss-sha256` 메타데이터 보유)일 때, **When** `AutoStrategy`로 재동기화하면, **Then** SHA-256 메타데이터 또는 멀티파트 ETag 비교로 동일함을 판별해 건너뛴다.
3. **Given** 다운로드 도중 전송 데이터가 손상되어 원격 체크섬과 불일치할 때, **When** `DownloadFile`이 검증을 마치면, **Then** `ErrChecksumMismatch`를 반환하고 기존 로컬 파일을 덮어쓰지 않는다.
4. **Given** `--dry-run` 옵션으로 동기화를 실행할 때, **When** 변경 대상이 있어도, **Then** 실제 업로드·다운로드·삭제를 수행하지 않고 예정된 작업만 보고한다.

### 시나리오 3 - Cobra + Viper CLI로 프로파일 및 파일 관리 (P3)

사용자는 YAML 설정 파일 또는 `OSS_*` 환경 변수로 프로파일을 관리하고, `oss` CLI 명령으로 목록 조회, 상세 확인, 단일 복사, 디렉터리 동기화, 삭제를 수행한다.

**우선순위 이유:** 사람이 터미널과 스크립트에서 MVP 기능을 즉시 검증하고 사용할 수 있게 한다.

**독립 검증 방법:** 메모리 저장소를 주입한 Cobra CLI 통합 테스트와 실제 바이너리 빌드 후 `--help` 실행으로 검증한다.

**수용 시나리오:**

1. **Given** `SecretKey`와 `SessionToken`이 담긴 프로파일 설정이 있을 때, **When** `oss profile show`를 실행하면, **Then** 민감 값은 `"***"`로 마스킹되어 출력된다.
2. **Given** 원격 버킷과 로컬 디렉터리가 있을 때, **When** `oss ls`, `oss stat`, `oss cp`, `oss sync`, `oss rm`을 실행하면, **Then** 각 명령이 결과를 텍스트 또는 `--json` 형식으로 출력하고, `oss sync`는 업로드·다운로드·건너뜀·절감 바이트 요약을 표시한다.

### 엣지 케이스

- 멀티파트 업로드 ETag(`"<hex>-<partCount>"`)는 전체 MD5와 다르므로 단일 파트 MD5 비교를 적용하지 않고 파트 크기 기준 멀티파트 ETag 또는 `oss-sha256` 메타데이터로 비교한다.
- SSE-KMS/SSE-C 암호화 객체는 ETag가 원본 MD5가 아니므로 `oss-sha256` 메타데이터나 크기+수정 시각으로 안전하게 판정한다.
- `ossfs.CleanKey`는 `..` 경로 이탈과 빈 키/잘못된 세그먼트를 거부하고 앞쪽 `/`를 정리해 `ErrInvalidKey`를 반환한다.
- `WithRetry`는 `ErrNotFound`, `ErrInvalidKey`, `ErrChecksumMismatch`, `ErrNotSupported` 같은 영구 오류를 재시도하지 않으며, `Put` 재시도는 `io.ReadSeeker`를 원위치로 되감아 쓸 수 있을 때만 수행한다.
- 멀티파트 업로드 중 어느 한 파트라도 실패하거나 컨텍스트가 취소되면 `AbortMultipartUpload`를 호출해 미완료 파트를 정리한다.
- `HeadObject` 404 응답이 서비스마다 `NoSuchKey`, `NotFound`, HTTP 404 상태 코드 등으로 다르게 올 수 있으므로 모두 `ErrNotFound`로 매핑한다.
- `oss profile show`와 로그는 `SecretKey`, `SessionToken` 원문을 절대 출력하지 않는다.

## 요구사항 (필수)

- **FR-001**: `pkg/ossfs`는 `cobra`, `viper`, `echo`, `bubbletea`, `wails`를 임포트하지 않는 독립 패키지로 `Store` 인터페이스(`Stat`, `List`, `Get`, `Put`, `Delete`, `Close`)를 제공해야 한다.
- **FR-002**: `pkg/ossfs`는 `Unwrap()` 체인을 순회해 선택 기능(`ServerSideCopier`, `BatchDeleter`, `Presigner`)을 탐색하는 `AsCapability` 헬퍼를 제공해야 한다.
- **FR-003**: `pkg/ossfs`는 `io/fs.FS`, `io/fs.StatFS`, `io/fs.ReadDirFS`를 구현하는 `AsIOFS` 어댑터를 제공해야 한다.
- **FR-004**: `pkg/ossfs`는 스레드 안전한 드라이버 레지스트리(`Register`, `Open`, `Drivers`)와 미들웨어(`WithLogging`, `WithRetry`, `WithProgress`)를 제공해야 한다.
- **FR-005**: `driver/memory`는 인메모리 `Store`, `ServerSideCopier`, `BatchDeleter`를 제공하고 `ContentMD5` 불일치를 거부해야 한다.
- **FR-006**: `driver/s3`는 `s3`와 `s3-compat` 드라이버를 등록해야 하며, `s3-compat`은 기본으로 `UsePathStyle=true`와 `RequestChecksumCalculationWhenRequired` / `ResponseChecksumValidationWhenRequired`를 적용해야 한다.
- **FR-007**: `driver/s3`의 `Put`은 파트 크기 이하일 때 `Content-MD5`를 포함한 단일 `PutObject`, 초과 시 `CreateMultipartUpload` → 파트별 `Content-MD5` `UploadPart` → `CompleteMultipartUpload`(오류 시 `AbortMultipartUpload`)를 수행하고 `ChecksumSHA256`이 주어지면 `oss-sha256` 메타데이터로 기록해야 한다.
- **FR-008**: `Syncer`는 `AutoStrategy`(크기 → SHA-256 → 단일 파트 MD5 ETag → 멀티파트 ETag → 크기+수정 시각), `ETagStrategy`, `SizeModTimeStrategy`를 지원하고 `--dry-run`, `--delete`, `--force`, 병렬 워커 수, 임시 파일 기반 원자적 다운로드 검증을 제공해야 한다.
- **FR-009**: `internal/config`는 Viper로 명시 경로, `OSS_CONFIG`, `./oss.yaml`, `~/.config/oss/config.yaml`, `OSS_*` 환경 변수를 읽어 프로파일 설정을 제공하고 민감 필드를 마스킹할 수 있어야 한다.
- **FR-010**: `cmd/oss`는 `--config`, `--profile`, `--verbose`, `--json` 전역 플래그와 `profile (list|show)`, `ls`, `stat`, `cp`, `rm`, `sync` 명령을 제공해야 한다.

### 핵심 데이터 (선택)

- **ObjectInfo**: 원격 객체의 키, 크기, 수정 시각, 정리된 ETag, 체크섬(MD5/SHA-256/CRC32C), 사용자 메타데이터, 스토리지 클래스, 멀티파트 파트 수.
- **FileDigests**: 로컬 파일의 크기, MD5, SHA-256, 멀티파트 ETag, 파트 수, 파트 크기.
- **SyncReport**: 동기화 실행 결과(업로드/다운로드/건너뜀/삭제/실패 건수, 전송 바이트, 절감 바이트, 이벤트 목록).
- **ProfileConfig**: 스토리지 드라이버, 버킷, 리전, 엔드포인트, 자격 증명, 경로 스타일 여부, 기본 체크섬 비활성화 여부, 기본 파트 크기, 동시성 설정.

## 성공 기준 (필수)

- **SC-001**: `go list -f '{{.Imports}}' ./pkg/ossfs/...` 결과에 `cobra`, `viper`, `echo`, `bubbletea`, `wails`가 0건이다.
- **SC-002**: 동일 디렉터리를 2회 연속 동기화할 때 2회차 `BytesTransferred`가 0이고 `BytesSaved`가 전체 파일 크기 합계와 같다.
- **SC-003**: `go vet ./...`와 `go test -race ./...`가 오류 없이 통과한다.
- **SC-004**: `go build -o bin/oss ./cmd/oss`로 바이너리가 정상 빌드되고 `--help`, `sync --help`가 정상 출력된다.
- **SC-005**: `oss profile show` 출력에 `SecretKey`, `SessionToken` 원문이 나타나지 않고 `"***"`로 마스킹된다.

## 가정

- Go 1.27.5 환경과 `aws-sdk-go-v2`, `cobra`, `viper` 모듈을 사용한다.
- 원격 경로는 CLI 인자에서 `remote:<key>` 또는 `oss://<key>` 형식으로 로컬 경로와 구분한다.
- S3 호환 스토리지의 기본 리전은 비어 있을 때 `us-east-1`을 사용한다.
- `oss` 저장소의 코드 주석과 사용자 출력 메시지는 한국어로 작성한다.

## 비목표

- Bubbletea TUI 및 CSP 간 마이그레이션 오케스트레이션(Phase 2).
- Echo v5 API 서버, React + Tailwind + shadcn/ui 웹 UI, Wails 데스크톱 앱(Phase 3).
- FUSE / NFS / WebDAV 파일 탐색기 마운트(Phase 4).
- GCS, Azure Blob 등 비-S3 네이티브 드라이버.
- 로컬에서 실제 외부 AWS/MinIO 계정에 붙는 라이브 E2E 테스트(단위/스텁 테스트로 대체).

## 변경 범위

- **수정해도 되는 곳:** `go.mod`, `go.sum`, `Makefile`, `ARCHITECTURE.md`, `README.md`, `docs/`, `pkg/ossfs/`, `internal/config/`, `cmd/oss/`, 예약 디렉터리 `.gitkeep`
- **건드리면 안 되는 곳:** `.claude/`, `.githooks/`, `.github/`, `.gitleaks.toml`, `.gitmessage`, `CLAUDE.md`
- **종료 조건:** `go mod tidy`, `go vet ./...`, `go test -race ./...`, `cmd/oss` 빌드·도움말 확인, `pkg/ossfs` 의존성 격리 확인 완료
