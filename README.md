# OSS — 통합 Object Storage 관리 모노레포

여러 CSP의 Object Storage(AWS S3, S3 호환 스토리지 및 향후 타 CSP)를 단일 공용 Go 패키지(`pkg/ossfs`) 위에 올려 CLI, TUI, 웹, 데스크톱 앱, OS 파일 탐색기 마운트로 관리하는 프로젝트다.

단계별 로드맵과 기능 명세는 [docs/ROADMAP.md](./docs/ROADMAP.md)에서 확인할 수 있다.

## 목적과 주요 기능

현재 **Phase 1 ~ Phase 18** 범위가 구현되어 있다(Phase 19 OpenStack Swift 예정).

- **독립 공용 패키지(`pkg/ossfs`)**: CLI·웹·GUI·로거 의존성이 없는 순수 Go 표준 라이브러리 패키지로 `Store`, `Logger`, 선택 기능(`ServerSideCopier`, `BatchDeleter`, `Presigner`) + `AsCapability`, Go 표준 `io/fs.FS` 어댑터(`AsIOFS`), 레지스트리, 미들웨어(`WithLogging`, `WithRetry`, `WithProgress`)를 제공한다.
- **영문 로그(`uber-go/zap`) 및 다국어(i18n)**: 런타임 오류와 로그는 영어로 통일하며, 기본 표시 언어는 영어(`en`)다. `--lang ko`(또는 `OSS_LANG`, 설정 파일 `language`)로 한국어 전환이 가능하며, 새 언어는 `internal/i18n/locales/<lang>.json` 파일만 추가해 확장할 수 있다.
- **CSP 네이티브 우선 인증 + 평문 키 차단 + OS 키체인(`internal/config`, `internal/secret`)**: `oss.yaml`의 평문 `secret_key`/`session_token`은 기본 차단되며(명시적 opt-in: `OSS_ALLOW_PLAINTEXT_SECRETS=1`), AWS·Azure·GCP는 별도 참조가 없으면 `auth_mode: native`로 자동 설정된다. S3 호환 스토리지는 환경 변수 참조(`*_env`)나 `zalando/go-keyring` 기반 OS 키체인 참조(`secret_ref: keyring://oss/<profile>`)를 사용한다. `oss auth check --all`/`--strict`로 로컬 인증 준비 상태와 로그인 명령을 점검할 수 있다.
- **AWS S3 / S3 호환 드라이버(`driver/s3`)**: AWS SDK for Go v2 기반으로 `s3`와 `s3-compat`(MinIO, Cloudflare R2, Garage, RustFS 등)을 지원한다. `s3-compat`은 경로 스타일 주소 지정과 `RequestChecksumCalculationWhenRequired` 옵션을 기본 적용해 비호환 501 오류를 피한다.
- **Microsoft Azure Blob Storage 드라이버(`driver/azblob`)**: Azure SDK for Go 기반으로 `azblob`을 지원한다. `DefaultAzureCredential`(`native`), Connection String, Account Key(OS 키체인/환경 변수 참조), SAS 토큰을 지원하며, `Put Blob/Block From URL` 기반 무중계 `url-pull`과 Block Blob 멀티파트 업로드를 제공한다.
- **Google Cloud Storage 드라이버(`driver/gcs`) 및 STS Pull 어댑터(`internal/migrate/sts`)**: Google Cloud Go SDK 기반으로 `gcs`를 지원하며, ADC(`native`), 서비스 계정 JSON(`keyring`/`env`), `credentials_file` 인증, `CopierFrom` 서버사이드 복사, `ComposerFrom` 멀티파트 병합, V4 Signed URL을 제공한다. `OSS_GCP_PROJECT` 설정 시 Storage Transfer Service(`gcp-sts`) 기반 GCS 목적지 Pull 배치 이전을 자동 연동한다.
- **Oracle Cloud (OCI) Object Storage 드라이버(`driver/oci`)**: 공식 `oci-go-sdk/v65` 기반으로 `oci`를 지원하며, `~/.oci/config`·Resource/Instance Principal(`native`) 인증, Namespace 자동 조회, WorkRequest 기반 서버사이드 복사·메타데이터 갱신, PAR 사전 서명 URL, 멀티파트 업로드/조회를 제공한다.
- **IBM Cloud Object Storage (COS) v2 드라이버(`driver/ibmcos`)**: 공식 `ibm-cos-sdk-go-v2` 기반으로 `ibmcos`를 지원하며, IBM IAM OAuth(API Key + `service_instance_id`) 네이티브 인증과 HMAC 폴백·Presign, 3계층 메타데이터 보존, 배치 삭제, 멀티파트 업로드/조회를 제공한다.
- **최소 데이터 이동 동기화 및 공용 필터**: `AutoStrategy`(크기 → SHA-256 → MD5/ETag → 멀티파트 ETag → 크기+수정 시각), `ETagStrategy`, `SizeModTimeStrategy`로 변경된 파일만 전송하고, 공용 `ossfs.Filter`(`--include-prefix`, `--exclude-prefix`, `--include-suffix`, `--exclude-suffix`, `--include`, `--exclude`, `--key`, `--keys-file`)를 `oss sync`와 `oss migrate` 모두에서 지원한다. 포함 접두어 지정 시 서버사이드 `List(Prefix)` 조회를 최적화하고, `--delete` 사용 시 필터 범위 밖 파일·객체를 보호한다.
- **블록·파트 델타 업로드(`DeltaUploader`, Fixed + FastCDC)**: `oss cp --delta` / `oss sync --delta`로 변경되지 않은 조각은 서버 내부에서 재사용하고 바뀐 조각만 전송하며, `--chunking cdc` 지정 시 Normalized FastCDC 가변 청크 분할로 앞부분 삽입·삭제에도 오프셋이 밀린 블록·파트를 재사용한다(Azure Blob `GetBlockList(Committed)`, S3/호환 시프트 `UploadPartCopy` 5 MiB+, GCS 끝부분 Append `Compose`). 조건 미충족 시 일반 전체 업로드로 안전하게 폴백한다.
- **대용량 이어받기·이어올리기(Resume)**: `oss cp --resume` / `oss sync --resume`으로 다운로드 중단 시 `.oss.part`·메타 기반 Range 이어받기(원격 ETag 변경 시 자동 재다운로드), 업로드 중단 시 체크포인트와 `MultipartLister`(S3 `ListParts`, Azure `GetBlockList(Uncommitted)`, GCS 임시 파트) 기반 파트/블록 이어올리기를 지원한다. 방치된 미완료 세션은 `oss multipart list` / `clean`으로 조회·정리한다.
- **3계층 메타데이터 및 크로스 CSP 보존**: HTTP 시스템 헤더(`SystemMetadata`), 읽기 전용 운영 메타데이터(`VersionID`, `Encryption`, `StorageClass`), 사용자 지정 `Metadata`(내부 `oss-sha256` 분리)를 구분해 관리한다. Azure C# 식별자 제약(`ossk_`)과 비-ASCII 값(`oss-utf8:`)을 가역 인코딩하고, `MetadataUpdater`(`oss meta get/set`)로 본문 재업로드 없이 갱신하며, `oss migrate --metadata-mode best-effort|strict|skip`으로 CSP 한도(S3 2 KB, Azure 8 KB, GCS 8 KiB)를 제어한다.
- **무중계 우선 마이그레이션(`internal/migrate`)**: 동일 CSP `ServerSideCopy` → 원격 URL 직접 Pull(`URLPull`) → `ManagedTransferProvider`/`ManagedBatchProvider`(목적지 Pull 우선, 출발지 Push 차선, 소량 전송 임계치 자동 전환, 임시 매니페스트 CSV 자동 정리) → 디스크 무사용 `io.Pipe` 및 대용량 병렬 Range 멀티파트 `StreamingWorker` 순으로 전략을 선택한다. 단일 객체 키, `--include`/`--exclude` Glob 패턴, `--key`/`--keys-file` 명시적 키 목록 기반 부분 이전과 체크섬 이어받기, 사전 계획(`--dry-run`)을 지원한다.
- **Bubbletea TUI(`internal/tui`)**: `oss tui`로 키보드 탐색, 필터링, 프로파일 전환(`p`), 안전한 삭제 확인(`d`), 런타임 언어 전환(`L`: `en` ↔ `ko`)을 지원한다.
- **Cobra + Viper CLI(`cmd/oss`)**: YAML 설정 파일과 `OSS_*` 환경 변수 프로파일 관리(비밀키 마스킹), 조회, 복사, 삭제, 증분 동기화, 마이그레이션, TUI 실행을 제공한다.

- **웹 UI & Wails 데스크톱 앱(`internal/app`, `internal/server`, `cmd/oss-server`, `web/`, `desktop/`)**: Echo v5 REST + SSE 서버(기본 로컬 Bearer 토큰 인증)와 React + Tailwind CSS v4 + shadcn/ui 공용 프론트엔드, Wails 바인딩으로 웹과 데스크톱이 동일 UI를 재사용한다.

- **OS 파일 탐색기 마운트(`internal/mount`, `cmd/oss-mount`)**: macOS·Linux·Windows에서 커널 확장과 CGo 없이 동작하는 WebDAV 브리지, TTL 메타 캐시, 로컬 디스크 읽기 캐시, 쓰기 스테이징 버퍼, ETag 충돌 감지, 종료 시 안전 플러시(`FlushAll`)를 제공한다.

## 사전 요구사항

- Go 1.27.5 이상
- (선택) AWS S3 또는 S3 호환 스토리지 접속 정보

## 설치 방법

저장소를 받은 뒤 `cmd/oss` 바이너리를 빌드한다.

```sh
git clone https://github.com/jjang-go/oss.git
cd oss
make build
```

빌드된 바이너리는 `bin/oss`에 생성된다. 테스트와 정적 검사는 아래 명령으로 실행한다.

```sh
make vet
make test-race

# 실제 MinIO · RustFS Docker 통합 테스트
make test-integration-up
make test-integration
make test-integration-down
```

## 사용 예시

### 1. 설정 파일(`oss.yaml` 또는 `~/.config/oss/config.yaml`)

```yaml
default_profile: aws-prod
profiles:
  aws-prod:
    driver: s3
    bucket: my-prod-bucket
    region: ap-northeast-2
    auth_mode: native
    aws_profile: corp-sso
  r2-prod:
    driver: s3-compat
    bucket: app-assets
    endpoint: https://<account-id>.r2.cloudflarestorage.com
    auth_mode: keyring
    access_key: <ACCESS_KEY>
    secret_ref: keyring://oss/r2-prod
    use_path_style: false
    part_size_mb: 8
    concurrency: 4
  azure-prod:
    driver: azblob
    bucket: my-container
    auth_mode: native
    access_key: <STORAGE_ACCOUNT_NAME>
  azure-key:
    driver: azblob
    bucket: my-container
    auth_mode: keyring
    access_key: <STORAGE_ACCOUNT_NAME>
    secret_ref: keyring://oss/azure-key
  gcs-prod:
    driver: gcs
    bucket: my-gcs-bucket
    gcp_project: my-gcp-project
    auth_mode: native
  gcs-sa:
    driver: gcs
    bucket: my-gcs-bucket
    gcp_project: my-gcp-project
    auth_mode: keyring
    secret_ref: keyring://oss/gcs-sa
```

OS 키체인에 비밀키를 저장하고 검증하는 예시(macOS/Linux/Windows 공통):

```sh
printf '%s' '<SECRET_KEY>' | ./bin/oss auth set-secret r2-prod
./bin/oss auth check r2-prod
./bin/oss auth check --all
./bin/oss auth check aws-prod --strict
./bin/oss auth delete-secret r2-prod
```

### 2. CLI 명령 예시

```sh
# 프로파일 확인 (비밀키·세션토큰은 "***"로 마스킹됨)
./bin/oss profile list
./bin/oss profile show minio

# 목록 및 메타데이터 조회
./bin/oss ls docs/
./bin/oss ls --recursive
./bin/oss stat docs/hello.txt
./bin/oss meta get docs/hello.txt
./bin/oss meta set docs/hello.txt --cache-control "public, max-age=300" --meta app-env=prod --unset old-key

# 단일 파일 복사 (로컬 ↔ 원격, 또는 원격 간 서버사이드 복사)
./bin/oss cp ./hello.txt remote:docs/hello.txt
./bin/oss cp oss://docs/hello.txt ./hello.txt
./bin/oss cp remote:docs/hello.txt remote:backup/hello.txt

# 체크섬/ETag 기반 증분 디렉터리 동기화 (prefix/suffix/glob/keys 부분 필터 포함)
./bin/oss sync ./local-dir remote:backup --dry-run
./bin/oss sync ./local-dir remote:backup --strategy auto --delete
./bin/oss sync ./local-dir remote:backup --include-prefix 2026/ --include-suffix .json --exclude-suffix .tmp.json
./bin/oss cp ./big.iso remote:backups/big.iso --resume
./bin/oss cp remote:backups/big.iso ./big.iso --resume
./bin/oss cp ./big.iso remote:backups/big.iso --delta
./bin/oss sync ./local-dir remote:backups --delta
./bin/oss cp ./archive.tar remote:backups/archive.tar --chunking cdc
./bin/oss multipart list --prefix backups/
./bin/oss multipart clean --prefix backups/ --older-than 24h --dry-run

# 삭제
./bin/oss rm docs/hello.txt
./bin/oss rm --prefix backup/old/

# 무중계 우선 프로파일 간 마이그레이션 (--dry-run 계획 확인, 한국어 출력 예시)
./bin/oss migrate aws-prod:src/ r2-prod:dst/ --dry-run
./bin/oss --lang ko migrate aws-prod:src/ r2-prod:dst/ --strategy auto
./bin/oss migrate minio:data/ rustfs:data/ --include '*.bin' --exclude '*.tmp' --part-concurrency 4
./bin/oss migrate minio:data/ rustfs:data/ --include-prefix 2026/ --include-suffix .parquet --exclude-prefix 2026/tmp/
./bin/oss migrate minio: rustfs:archive/ --key data/a.json --keys-file keys.txt
./bin/oss migrate aws-prod:src/ azure-prod:dst/ --metadata-mode best-effort

# Bubbletea 대화형 TUI 탐색기 (L 키로 실행 중 en ↔ ko 전환)
./bin/oss tui

# Echo v5 API 서버 + 웹 UI 빌드 실행
make build-server
cd web && npm install && npm run build && cd ..
./bin/oss-server --web-dir web/dist

# Wails 데스크톱 앱 빌드 (wails CLI 설치 필요)
cd desktop && wails build -tags wails

# OS 파일 탐색기 마운트 (macOS / Linux / Windows 공통, 커널 확장 불필요)
make build-mount
./bin/oss-mount --profile aws-prod --addr 127.0.0.1:9090 --cache-mode writes
# macOS Finder Cmd+K -> http://127.0.0.1:9090/
# Linux: gio mount dav://127.0.0.1:9090/
# Windows: net use Z: http://127.0.0.1:9090/
```

### 3. `pkg/ossfs` 라이브러리 단독 사용 예시

```go
import (
	"context"
	"github.com/jjang-go/oss/pkg/ossfs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

store, err := ossfs.Open(ctx, ossfs.DriverConfig{
	Driver:   "s3-compat",
	Bucket:   "dev-bucket",
	Endpoint: "http://localhost:9000",
})
```

## 문서

- [아키텍처 지도](./ARCHITECTURE.md)
- [로드맵](./docs/ROADMAP.md)
- [Phase 1 명세](./docs/specs/phase1-core-cli.md)
- [실 클라우드 계정 E2E 검증 체크리스트](./docs/guides/cloud-e2e-checklist.md)
