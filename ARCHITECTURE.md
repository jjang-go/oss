# 아키텍처

- 마지막 점검: 2026-12-30

## 조감도

여러 CSP의 Object Storage(AWS S3, S3 호환 스토리지 및 향후 타 CSP)를 단일 공용 Go 패키지(`pkg/ossfs`) 위에 올려 CLI, TUI, 웹, 데스크톱 앱, OS 파일 탐색기 마운트로 관리하는 모노레포다. Phase 1 코어/CLI에 이어 Phase 2에서 영문 오류·로그(`uber-go/zap`), 다국어 기반(`go-i18n/v2`, 기본 `en` + `ko`), 무중계 우선 마이그레이션 엔진(`internal/migrate`), Bubbletea TUI 탐색기(`internal/tui`)를 제공한다.

## 코드맵

### `pkg/ossfs`

외부 프로젝트에서도 단독으로 재사용할 수 있는 표준 라이브러리 전용 Object Storage 공용 패키지다. 핵심 이름: `Store`, `Logger`, `Field`, `NopLogger`, `AuthConfig`, `DriverConfig`, `ObjectInfo`, `SystemMetadata`, `MetadataMode`, `MetadataModeBestEffort`, `MetadataModeStrict`, `MetadataModeSkip`, `MetadataUpdateOptions`, `MetadataUpdater`, `AsMetadataUpdater`, `UploadedPart`, `MultipartUploadInfo`, `MultipartLister`, `AsMultipartLister`, `DeltaUploadOptions`, `DeltaUploadResult`, `DeltaUploader`, `AsDeltaUploader`, `ChunkingMode`, `ChunkingFixed`, `ChunkingCDC`, `CDCConfig`, `ComputeCDCChunks`, `ChunkIndex`, `EncodeChunkIndexV2`, `DecodeChunkIndexV2`, `ChunkHash`, `EncodeChunkIndex`, `DecodeChunkIndex`, `DownloadCheckpoint`, `UploadCheckpoint`, `PrepareTransferMetadata`, `EncodeAzureMetaKey`, `DecodeAzureMetaKey`, `EncodeMetadataValue`, `DecodeMetadataValue`, `SplitMetadata`, `ListOptions`, `ListPage`, `GetOptions`, `PutOptions`, `CleanKey`, `CleanPrefix`, `ServerSideCopier`, `BatchDeleter`, `Presigner`, `CompletedPart`, `MultipartInitOptions`, `MultipartUploader`, `URLCopyOptions`, `URLCopier`, `AsCapability`, `AsMultipartUploader`, `AsURLCopier`, `AsIOFS`, `Register`, `Open`, `WithLogging`, `WithRetry`, `WithProgress`, `ComputeFileDigests`, `ComputeMultipartETag`, `Filter`, `CompiledFilter`, `ParseKeysReader`, `LoadKeysFile`, `CompareStrategy`, `AutoStrategy`, `ETagStrategy`, `SizeModTimeStrategy`, `Syncer`, `Reason*`.

### `pkg/ossfs/driver/memory`

테스트와 로컬 시뮬레이션을 위한 스레드 안전한 인메모리 드라이버다. `ContentMD5`·`ChecksumSHA256` 검증과 `ServerSideCopier`, `BatchDeleter`, `MultipartUploader`, `MultipartLister`, `DeltaUploader`, `MetadataUpdater`를 구현한다. 핵심 이름: `Store`, `New`, `ActiveMultipartCount`.

### `pkg/ossfs/driver/s3`

AWS SDK for Go v2 기반 `s3` 및 `s3-compat` 드라이버다. `s3-compat`은 경로 스타일 주소 지정과 필수 시 체크섬 계산 옵션을 기본으로 켜며 6개 HTTP 시스템 헤더·`VersionID`·`Encryption`·`MultipartLister`(`ListParts`/`ListMultipartUploads`)·`DeltaUploader`(고정/FastCDC 청크 해시 매핑 기반 시프트 `UploadPartCopy` 5 MiB+ 파트 재사용)·`MetadataUpdater`(자기 `CopyObject(REPLACE)` 및 5 GiB 초과 `UploadPartCopy`)를 지원한다. 핵심 이름: `Store`, `New`, `NewWithClient`, `Options`.

### `pkg/ossfs/driver/azblob`

Azure SDK for Go(`sdk/storage/azblob`, `sdk/azidentity`) 기반 `azblob` 드라이버다. Connection String, SAS 토큰, SharedKey(`static`/`env`/`keyring`), `DefaultAzureCredential`(`native`) 인증을 지원하며 `MultipartUploader`(Block Blob), `MultipartLister`(`GetBlockList(Uncommitted)`·`UncommittedBlobs`), `DeltaUploader`(고정/FastCDC `GetBlockList(Committed)` 기반 오프셋 비의존 블록 재사용), `Presigner`(SAS), `URLCopier`(`Put Blob/Block From URL` 무중계 Pull), `ServerSideCopier`, `BatchDeleter`, `MetadataUpdater`(`SetHTTPHeaders` 시 `ContentMD5` 보존 + `SetMetadata`)를 구현한다. 메타데이터 키 제약(`oss-sha256` ↔ `oss_sha256` 및 `ossk_` 가역 인코딩)과 비-ASCII 값 인코딩을 자동 변환한다. 핵심 이름: `Store`, `New`, `NewWithServiceClient`, `Options`, `DefaultURLCopyThreshold`.

### `pkg/ossfs/driver/gcs`

Google Cloud Go SDK(`cloud.google.com/go/storage`) 기반 `gcs` 드라이버다. ADC(`native`), 서비스 계정/사용자 인증 JSON(`static`/`env`/`keyring`), 자격 증명 파일(`credentials_file`)을 지원하며 `ServerSideCopier`(`CopierFrom`), `MultipartUploader`(`ComposerFrom` 기반, 32개 초과 시 다단계 병합 및 임시 컴포넌트 정리), `MultipartLister`(임시 파트 프리픽스 조회), `DeltaUploader`(끝부분 Append `Compose`), `Presigner`(V4 Signed URL), `BatchDeleter`, `MetadataUpdater`(`ObjectHandle.Update` 및 삭제·교체 시 `CopierFrom` 자기 복사)를 구현한다. 핵심 이름: `Store`, `New`, `NewWithClient`, `Options`.

### `pkg/ossfs/driver/oci`

OCI Go SDK(`github.com/oracle/oci-go-sdk/v65/objectstorage`) 기반 `oci` 드라이버다. `~/.oci/config`·Resource/Instance Principal(`native`) 및 raw RSA 키(`static`/`env`/`keyring`) 인증과 `Namespace` 자동 조회를 지원하며 `ServerSideCopier`(`CopyObject` + WorkRequest 폴링), `BatchDeleter`, `MultipartUploader`, `MultipartLister`, `MetadataUpdater`(자기 복사 + `oss-sha256` 보존), `Presigner`(PAR)를 구현한다. 핵심 이름: `Store`, `New`, `NewWithClient`, `Options`.

### `pkg/ossfs/driver/ibmcos`

IBM COS Go SDK v2(`github.com/IBM/ibm-cos-sdk-go-v2`) 기반 `ibmcos` 드라이버다. IBM IAM OAuth(API Key + `service_instance_id`)와 HMAC 인증을 지원하며 `ServerSideCopier`, `BatchDeleter`, `MultipartUploader`, `MultipartLister`, `MetadataUpdater`(자기 복사 + `oss-sha256` 보존), `Presigner`(HMAC 전용, `CanPresign()`)를 구현한다. 핵심 이름: `Store`, `New`, `NewWithClient`, `Options`.

### `internal/config`

Viper로 YAML 설정 파일(`OSS_CONFIG`, `./oss.yaml`, `~/.config/oss/config.yaml`)과 `OSS_*` 환경 변수를 읽어 프로파일, 인증 참조(`auth_mode`, `aws_profile`, `*_env`, `secret_ref`), 기본 표시 언어(`Language`)를 관리한다. 기본 로딩은 YAML 평문 `secret_key`/`session_token`을 차단(`ErrPlaintextSecretInConfig`)하고, AWS/Azure/GCP는 `native`를 기본값으로 정규화하며, 로컬 인증 체인 존재 여부(`ProbeNativeAuth`)를 비밀 원문 읽기 없이 점검한다. 핵심 이름: `AppConfig`, `ProfileConfig`, `Load`, `LoadOptions`, `LoadWithOptions`, `ErrPlaintextSecretInConfig`, `EffectiveAuthMode`, `Validate`, `NativeAuthStatus`, `ProbeNativeAuth`, `Masked`, `ResolveSecrets`, `ToDriverConfig`, `ResolveProfile`.

### `internal/secret`

`zalando/go-keyring`으로 macOS Keychain, Linux Secret Service, Windows Credential Manager를 단일 인터페이스로 감싸는 크로스플랫폼 비밀값 저장소다. 핵심 이름: `Store`, `OSKeyring`, `MemoryStore`, `ParseKeyringRef`, `ResolveRef`, `DefaultService`.

### `internal/logging`

`uber-go/zap` 기반 stderr 영문 구조화 로거와 `pkg/ossfs.Logger` 어댑터를 제공한다. 핵심 이름: `New`, `NewOSSFSAdapter`.

### `internal/i18n`

`go-i18n/v2`와 `//go:embed locales/*.json`으로 기본 영어(`en`), 한국어(`ko`) 및 향후 추가 언어 카탈로그를 로드한다. 핵심 이름: `Localizer`, `New`, `ResolveLanguage`, `SupportedLanguages`, `Reason`.

### `internal/migrate`

로컬 중계를 최소화하는 전략 기반 마이그레이션 엔진이다(`ServerSideCopy` → `URLPull` → `ManagedTransfer` 목적지 Pull 우선·출발지 Push 차선 → `StreamingWorker` 파이프/병렬 Range 멀티파트). 공용 `ossfs.Filter` 기반 부분 이전(단일 키, `prefix`/`suffix`/Glob, 명시적 `Keys`), `ossfs.MetadataMode`(`best-effort`/`strict`/`skip`) 기반 크로스 CSP 메타데이터 보존, 임시 CSV 매니페스트 수명주기, 소량 전송 임계치 자동 전환을 지원한다. 핵심 이름: `Engine`, `Endpoint`, `Options`, `Strategy`, `URLPullStrategy`, `TransferDirection`, `DirectionPull`, `DirectionPush`, `ManagedCapabilities`, `ManagedBatchProvider`, `ManagedBatchRequest`, `ManagedTransferProvider`, `RegisterManagedProvider`, `RegisterManagedBatchProvider`, `FindManagedBatchProvider`, `FilterOptions`, `ParseKeysReader`, `LoadKeysFile`, `MigrationPlan`, `MigrationReport`.

### `internal/migrate/sts`

Google Cloud Storage Transfer Service(STS)를 `ManagedBatchProvider`(`DirectionPull`, GCS 목적지 전용)로 연결하는 어댑터다. `CreateTransferJob` → `RunTransferJob` → LRO 대기와 임시 CSV 매니페스트 연동, 로컬 에뮬레이터 루프백 보호를 지원한다. 핵심 이름: `Provider`, `Config`, `ClientFactory`, `NewProvider`.

### `internal/migrate/datasync`

AWS DataSync를 `ManagedBatchProvider`(`DirectionPull`/`DirectionPush` 양방향)로 연결하는 어댑터다. `Client` 인터페이스와 `ClientFactory` 주입, 임시 매니페스트 연동, 운영 모드 로컬 루프백 차단을 지원한다. 핵심 이름: `Provider`, `Config`, `Client`, `NewPullProvider`, `NewPushProvider`, `RegisterAll`.

### `internal/migrate/r2slurper`

Cloudflare R2 Super Slurper를 `ManagedBatchProvider`(`DirectionPull`, R2 목적지 전용)로 연결하는 REST API 어댑터다. 핵심 이름: `Provider`, `Config`, `NewProvider`.

### `internal/migrate/azmover`

Azure Storage Mover를 `ManagedBatchProvider`(`DirectionPull`, Azure Blob 목적지 전용)로 연결하는 ARM REST API 어댑터다. 핵심 이름: `Provider`, `Config`, `TokenProvider`, `NewProvider`.

### `internal/tui`

Bubbletea + Lipgloss 기반 대화형 탐색기다. 런타임 언어 전환(`L` 키), 인플레이스 상세 조회(`i` 키, 3계층 메타데이터 표시), 안전한 삭제 확인, CJK 전각 문자 폭 정렬을 지원한다. 핵심 이름: `Model`, `ProfileEntry`, `NewModel`.

### `cmd/oss`

Cobra 기반 CLI 진입점과 서브커맨드(`auth`, `profile`, `ls`, `stat`, `meta`, `cp`, `rm`, `sync`, `multipart`, `migrate`, `tui`)다. 핵심 이름: `NewRootCmd`, `Options`, `StoreOpener`.

### `internal/app`

Echo v5 HTTP 서버와 Wails 데스크톱 앱이 공유하는 프레임워크 비의존 애플리케이션 서비스 계층이다. 프로파일 요약(비밀값 제외), 객체 CRUD 및 일괄 삭제(`DeleteObjects`), 메타데이터 갱신(`UpdateObjectMetadata`), 미완료 멀티파트 조회·중단·일괄 정리(`ListMultipartUploads`, `AbortMultipartUpload`, `CleanMultipartUploads`), 스트리밍 다운로드, 비동기 마이그레이션 작업 허브, 실시간 이벤트 구독을 제공한다. 핵심 이름: `Service`, `ProfileSummary`, `BatchDeleteResult`, `BatchDeleteError`, `MultipartCleanResult`, `MigrateRequest`, `JobInfo`, `JobEvent`, `NewService`.

### `internal/server`

Echo v5(`github.com/labstack/echo/v5`) 기반 REST API(메타데이터 `PATCH`, 미완료 멀티파트 조회/중단/정리, 일괄 삭제, 인라인 미리보기 다운로드 `?inline=1`, 필터·`metadataMode` 마이그레이션 포함), 스트리밍 업로드/다운로드, SSE(`/api/events`), 상수 시간 Bearer 토큰 인증, CORS, 정적 SPA 서빙을 제공한다. 핵심 이름: `New`, `Config`.

### `cmd/oss-server`

Echo v5 API 서버 진입점이다. 기본 `127.0.0.1:8080` 바인딩과 자동 생성 Bearer 토큰을 제공한다.

### `web`

Vite + React 19 + TypeScript + Tailwind CSS v4 + shadcn/ui 스타일 컴포넌트로 작성한 공용 프론트엔드다. 다크/라이트 CSS 변수 테마, 접기 가능한 워크스페이스 사이드바(`Sidebar`, `TopBar`, `TokenModal`), 대시보드(`OverviewPage`), 풀폭 탐색기(`ExplorerPage`, `BreadcrumbBar`, `BulkActionBar`), 우측 인스펙터 시트(`InspectorSheet`, `PreviewPane`, `MetadataEditor`), 전송·마이그레이션 작업 센터(`ActivityDrawer`, `MigrateModal`, `MultipartsModal`)로 구성되며 `OssApiClient`(`HttpApiClient` / `WailsApiClient`) 어댑터로 웹과 데스크톱이 동일 UI를 재사용한다. 핵심 이름: `App`, `OssApiClient`, `UnauthorizedError`, `createApiClient`, `useTheme`, `useTransfers`.

### `desktop`

Wails 데스크톱 앱 바인딩 계층이다. `app.go`는 CGo/`wails` CLI 없이도 테스트되며, `main.go`는 `//go:build wails` 태그로 네이티브 빌드에 사용한다. 핵심 이름: `App`, `NewApp`.

### `internal/mount`

Object Storage를 로컬 파일 탐색기에 마운트하기 위한 VFS 계층(TTL 메타데이터 캐시, 로컬 읽기 캐시, 쓰기 스테이징 버퍼, `baseETag` 동시 수정 충돌 감지, `FlushAll` 안전 언마운트)과 `golang.org/x/net/webdav` 크로스플랫폼 브리지를 제공한다. 핵심 이름: `VFS`, `StagedWriter`, `Options`, `Stats`, `NewVFS`, `NewWebDAVHandler`, `MountHint`, `ErrReadOnly`, `ErrConflict`.

### `cmd/oss-mount`

macOS·Linux·Windows에서 커널 확장과 CGo 없이 실행되는 WebDAV 마운트 데몬 진입점이다. 종료 신호 수신 시 `vfs.Close`로 미반영 더티 파일을 플러시한다.

## 불변조건

- `pkg/ossfs`는 표준 라이브러리만 사용하며 `cobra`, `viper`, `zap`, `go-i18n`, `go-keyring`, `echo`, `bubbletea`, `wails`, `webdav`에 의존하지 않는다.
- `internal/app`은 `echo`나 `wails`를 임포트하지 않는다.
- 런타임 오류 원문과 구조화 로그는 영어로 통일한다.
- 도메인(`pkg/ossfs`, `internal/migrate`)은 자연어 문장 대신 영문 코드(`Reason*`)만 반환하고, `--json` 및 API 출력은 로케일과 무관하게 영문 코드를 유지한다.
- 모든 `internal/i18n/locales/*.json`은 기준 카탈로그 `en.json`과 동일한 키 집합을 유지한다.
- `SecretKey`, `SessionToken` 원문은 CLI 출력과 로그에 노출하지 않고 `Masked`로 가린다.
- `DownloadFile`은 임시 파일 검증 후에만 원자적으로 교체하고, 멀티파트 업로드 실패 시 `AbortMultipartUpload`를 호출한다.

## 계층과 경계

- 코어 경계: `pkg/ossfs`는 외부 의존성 없이 독립 유지되고, `internal/logging`이 `zap`을 `ossfs.Logger`로 어댑트한다.
- 다국어 경계: 번역은 프레젠테이션 계층(`cmd/oss`, `internal/tui`, 향후 웹/데스크톱)에서만 수행한다.
- 마이그레이션 경계: `ServerSideCopyStrategy`는 소스 데이터를 로컬로 내려받지 않고 `ServerSideCopier`만 호출한다.

## 횡단 관심사

- **로깅:** `internal/logging`의 `zap` 로거가 stderr로 영문 구조화 로그(`--verbose` 시 Debug 레벨)를 기록한다.
- **국제화(i18n):** `--lang` > `OSS_LANG` > `config.language` > `LC_ALL`/`LANG` > `en` 순으로 언어를 선택한다.
- **오류 처리:** 모든 드라이버 오류는 영문 센티넬 오류(`ErrNotFound`, `ErrInvalidKey`, `ErrChecksumMismatch`, `ErrNotSupported`, `ErrDriverNotFound`)로 매핑한다.
- **테스트 방식:** `memory` 드라이버, `httptest` S3 스텁, `zaptest/observer`, `i18n` 키 일치 검사, TUI 모델 상태 전이 테스트로 외부 계정 없이 검증한다. 실 클라우드 계정 검증은 `//go:build cloud_e2e` 태그가 붙은 `test/integration/cloud_e2e_test.go`로 opt-in 실행한다.
