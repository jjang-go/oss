# 아키텍처

- 마지막 점검: 2026-12-28

## 조감도

여러 CSP의 Object Storage(AWS S3, S3 호환 스토리지 및 향후 타 CSP)를 단일 공용 Go 패키지(`pkg/ossfs`) 위에 올려 CLI, TUI, 웹, 데스크톱 앱, OS 파일 탐색기 마운트로 관리하는 모노레포다. Phase 1(MVP)에서는 `pkg/ossfs` 코어, `memory`·`s3`/`s3-compat` 드라이버, 체크섬/ETag 기반 최소 데이터 이동 동기화, Viper 설정 로더, Cobra CLI를 제공한다.

## 코드맵

### `pkg/ossfs`

외부 프로젝트에서도 단독으로 재사용할 수 있는 Object Storage 공용 코어 패키지다. 핵심 이름: `Store`, `ObjectInfo`, `ListOptions`, `ListPage`, `GetOptions`, `PutOptions`, `CleanKey`, `CleanPrefix`, `ServerSideCopier`, `BatchDeleter`, `Presigner`, `AsCapability`, `AsIOFS`, `Register`, `Open`, `WithLogging`, `WithRetry`, `WithProgress`, `ComputeFileDigests`, `ComputeMultipartETag`, `CompareStrategy`, `AutoStrategy`, `ETagStrategy`, `SizeModTimeStrategy`, `Syncer`.

### `pkg/ossfs/driver/memory`

테스트와 로컬 시뮬레이션을 위한 스레드 안전한 인메모리 드라이버다. `ContentMD5`·`ChecksumSHA256` 검증과 `ServerSideCopier`, `BatchDeleter`를 구현한다. 핵심 이름: `Store`, `New`.

### `pkg/ossfs/driver/s3`

AWS SDK for Go v2 기반 `s3` 및 `s3-compat` 드라이버다. `s3-compat`은 경로 스타일 주소 지정과 필수 시 체크섬 계산 옵션을 기본으로 켠다. 단일/멀티파트 업로드(`Content-MD5` 및 `oss-sha256` 메타데이터 기록), `ServerSideCopier`, `BatchDeleter`, `Presigner`를 구현한다. 핵심 이름: `Store`, `New`, `NewWithClient`, `Options`.

### `internal/config`

Viper로 YAML 설정 파일(`OSS_CONFIG`, `./oss.yaml`, `~/.config/oss/config.yaml`)과 `OSS_*` 환경 변수를 읽어 프로파일을 관리한다. 핵심 이름: `AppConfig`, `ProfileConfig`, `Load`, `Masked`, `ToDriverConfig`, `ResolveProfile`.

### `cmd/oss`

Cobra 기반 CLI 진입점과 서브커맨드(`profile`, `ls`, `stat`, `cp`, `rm`, `sync`)다. 핵심 이름: `NewRootCmd`, `Options`, `StoreOpener`.

### 예약 디렉터리

- `cmd/oss-server`: Phase 3 Echo v5 REST + SSE API 서버
- `cmd/oss-mount`: Phase 4 OS 파일 탐색기 마운트 데몬
- `web`: Phase 3 React + Tailwind + shadcn/ui 웹 프론트엔드
- `desktop`: Phase 3 Wails 데스크톱 앱

## 불변조건

- `pkg/ossfs`는 `cobra`, `viper`, `echo`, `bubbletea`, `wails`에 의존하지 않는다.
- `SecretKey`, `SessionToken` 원문은 CLI 출력과 로그에 노출하지 않고 `Masked`로 가린다.
- `DownloadFile`은 동일 디렉터리의 임시 파일에 먼저 내려받아 체크섬을 검증한 뒤에만 원자적으로 교체한다.
- 멀티파트 업로드 도중 실패나 취소가 발생하면 `AbortMultipartUpload`로 미완료 파트를 정리한다.
- `WithRetry`는 `ErrNotFound`, `ErrInvalidKey`, `ErrChecksumMismatch`, `ErrNotSupported` 같은 영구 오류를 재시도하지 않는다.

## 계층과 경계

- 코어 경계: `pkg/ossfs`는 표준 라이브러리만 사용하고, `cmd/oss`와 `internal/config`가 `pkg/ossfs`를 호출한다.
- 드라이버 등록 경계: 각 드라이버는 `init()`에서 `ossfs.Register`로 등록하고, `cmd/oss/main.go`가 블랭크 임포트로 연결한다.
- 선택 기능 경계: 미들웨어로 감싼 `Store`에서 고급 기능을 호출할 때는 타입 단언 대신 `AsCapability`(또는 `AsServerSideCopier`, `AsBatchDeleter`, `AsPresigner`)로 `Unwrap` 체인을 탐색한다.

## 횡단 관심사

- **오류 처리:** 모든 드라이버 오류는 `ErrNotFound`, `ErrInvalidKey`, `ErrChecksumMismatch`, `ErrNotSupported`, `ErrDriverNotFound` 센티넬 오류로 매핑한다.
- **로깅:** `WithLogging` 미들웨어가 표준 `log/slog` 디버그 레벨로 작업·키·소요 시간·오류를 기록한다.
- **체크섬 정규화:** `pkg/ossfs` 내부 해시는 소문자 16진수로 통일하고 S3 헤더 경계에서만 Base64로 변환한다.
- **테스트 방식:** `memory` 드라이버와 `httptest` S3 스텁 서버, 주입 가능한 `StoreOpener`로 외부 계정 없이 단위·통합 테스트를 수행한다.
