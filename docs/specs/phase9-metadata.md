# 기능 명세: Phase 9 메타데이터 3계층·크로스 CSP 보존·`MetadataUpdater`

- 상태: 완료
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

Object Storage 객체의 메타데이터는 HTTP 표준 헤더, 스토리지 운영 정보(읽기 전용), 사용자 지정 메타데이터(키-값), 그리고 동기화 무결성용 내부 예약 키(`oss-sha256`)가 한데 섞이기 쉽다. 또한 CSP마다 키 규칙(Azure C# 식별자 제약), 값 인코딩(ASCII/UTF-8), 크기 한도(S3 2 KB, Azure 8 KB, GCS 8 KiB)가 달라 크로스 CSP 이전 시 메타데이터가 유실되거나 오류가 발생할 수 있다. 본문을 다시 올리지 않고 메타데이터만 제자리에서 수정하는 표준 인터페이스도 필요하다.

## 사용자 시나리오 (필수)

### 시나리오 1 - 3계층 메타데이터 분리 및 조회 (P1)

사용자가 `oss stat` 또는 `oss meta get`으로 객체를 조회할 때, HTTP 표준 시스템 메타데이터, 읽기 전용 운영 메타데이터, 사용자 지정 메타데이터가 명확히 분리돼 보이고 내부 예약 키(`oss-sha256`)는 사용자 메타데이터에 섞이지 않는다.

**우선순위 이유:** 내부 체크섬 키와 사용자 메타데이터가 혼재되면 사용자가 메타데이터를 교체·삭제할 때 무결성 정보가 유실된다.

**독립 검증 방법:** 단위 테스트 및 4종 Docker 에뮬레이터 통합 테스트에서 Put/Stat/Get 후 `ObjectInfo.Metadata`에 `oss-sha256`이 노출되지 않고 `Checksums.SHA256`으로 채워지는지 확인한다.

**수용 시나리오:**

1. **Given** `oss-sha256`과 사용자 메타데이터(`app-env`, `build.id`) 및 HTTP 시스템 헤더가 함께 저장된 객체가 있을 때, **When** `Stat` 또는 `Get`을 호출하면, **Then** HTTP 헤더 6종(Azure/GCS는 5종)과 `VersionID`/`Encryption`/`StorageClass`가 각각 구조체 필드로 분리되고 `Checksums.SHA256`만 채워지며 `Metadata`에는 사용자 키만 남는다.

### 시나리오 2 - 크로스 CSP 메타데이터 안전 변환 및 보존 모드 (P1)

사용자가 S3 → Azure → GCS → S3 순서로 객체를 이전할 때, 하이픈·점·숫자로 시작하는 키와 한글 UTF-8 값 및 HTTP 시스템 헤더가 가역적으로 보존된다. 사용자는 `--metadata-mode`로 `best-effort`, `strict`, `skip` 중 원하는 정책을 선택할 수 있다.

**우선순위 이유:** Azure Blob은 하이픈(`-`)이나 숫자로 시작하는 메타데이터 키를 거부하고, S3는 2 KB 사용자 메타데이터 한도와 ASCII HTTP 헤더 제약이 있다.

**독립 검증 방법:** `MinIO → Azurite → fake-gcs → RustFS` 릴레이 마이그레이션 통합 테스트와 `strict`/`best-effort`/`skip` 모드별 테스트로 검증한다.

**수용 시나리오:**

1. **Given** `app-env=prod`, `2026-tag=alpha`, `note=한국어-메타` 및 5개 HTTP 시스템 헤더가 있는 S3 객체가 있을 때, **When** 기본(`best-effort`) 모드로 `S3 → Azure → GCS → S3` 이전하면, **Then** 최종 S3 객체에 동일한 키·한글 값·HTTP 헤더가 보존된다.
2. **Given** S3 `Expires`가 설정된 객체 또는 S3 2 KB 한도를 초과하는 사용자 메타데이터가 있을 때, **When** `strict` 모드로 이전하면, **Then** `ErrMetadataInvalid` 또는 `ErrMetadataTooLarge` 오류로 중단한다.
3. **Given** `skip` 모드로 이전할 때, **When** 마이그레이션을 실행하면, **Then** `ContentType`을 제외한 시스템·사용자 메타데이터는 복사하지 않고 본문과 체크섬만 정상 이전한다.

### 시나리오 3 - 본문 재업로드 없는 메타데이터 인플레이스 갱신 (P1)

사용자가 `oss meta set` 또는 `MetadataUpdater.UpdateMetadata`로 객체의 HTTP 헤더나 사용자 메타데이터를 병합·삭제·교체하면, 본문을 로컬로 내려받거나 재업로드하지 않고 내부 `oss-sha256` 체크섬을 보존한 채 갱신한다.

**우선순위 이유:** 대용량 객체의 `Cache-Control`이나 태그성 메타데이터를 바꿀 때 본문 전체를 다시 보내는 비용을 없애야 한다.

**독립 검증 방법:** 4종 백엔드에서 `UpdateMetadata` 수행 후 본문 바이트, `Checksums.SHA256`, (Azure) `Checksums.MD5`가 보존되는지 검증한다.

**수용 시나리오:**

1. **Given** 기존 객체에 `app-env=dev`, `old=1` 및 `Checksums.SHA256`이 있을 때, **When** `app-env=prod` 병합 및 `old` 삭제를 요청하면, **Then** `app-env=prod`만 남고 본문·`Checksums.SHA256`·(Azure) `ContentMD5`는 그대로 유지된다.

### 엣지 케이스

- Azure `SetHTTPHeaders` 호출 시 기존 `ContentMD5`를 함께 전달하지 않으면 Azure가 `ContentMD5`를 지우므로 반드시 보존한다.
- Azure 기존 블롭에 `ossk_` 접두어가 없는 키가 있으면 그대로 읽고 `oss_sha256`은 `oss-sha256`으로 복원해 하위 호환성을 유지한다.
- `gcs`에서 `ObjectHandle.Update` 시 모든 사용자 메타데이터를 지우려면 `nil`이 아닌 빈 맵(`map[string]string{}`)을 전달한다.
- S3 자기 복사(`MetadataDirective: REPLACE`) 시 5 GiB 초과 객체는 `UploadPartCopy` 경로를 사용한다.

## 요구사항 (필수)

- **FR-001**: `pkg/ossfs`는 외부 의존성 없이 `SystemMetadata`, `MetadataMode`(`best-effort`, `strict`, `skip`), `MetadataUpdateOptions`, `MetadataUpdater` 선택 인터페이스를 정의해야 한다.
- **FR-002**: 모든 드라이버는 내부 예약 키(`oss-sha256`, `oss-internal-*`)를 `ObjectInfo.Metadata`에서 분리하고 `Checksums.SHA256`으로 노출하되, 와이어에는 기존 체크섬 호환 키를 계속 기록해야 한다.
- **FR-003**: `EncodeAzureMetaKey`/`DecodeAzureMetaKey`와 `EncodeMetadataValue`/`DecodeMetadataValue`로 Azure C# 식별자 제약과 비-ASCII 값을 가역 변환해야 한다.
- **FR-004**: `PrepareTransferMetadata`로 CSP별 용량 한도(S3 2 KB, Azure 8 KB, GCS 8 KiB)와 `Expires` 지원 여부를 `strict`/`best-effort`/`skip` 정책으로 처리해야 한다.
- **FR-005**: `memory`, `s3`, `azblob`, `gcs` 4종 드라이버가 모두 `MetadataUpdater`와 `VersionID`/`Encryption` 조회를 구현해야 한다.
- **FR-006**: `internal/migrate`, `internal/app`, CLI(`oss stat`, `oss meta get/set`, `oss migrate --metadata-mode`), i18n(`en`/`ko`)이 새 메타데이터 모델을 연동해야 한다.

## 성공 기준 (필수)

- **SC-001**: `pkg/ossfs` 루트 패키지는 계속 Go 표준 라이브러리만 임포트한다.
- **SC-002**: 4종 드라이버 단위 테스트와 `go test -race ./...`가 모두 통과한다.
- **SC-003**: `MinIO → Azurite → fake-gcs → RustFS` 릴레이 통합 테스트에서 5개 HTTP 시스템 헤더, 하이픈·점·숫자시작 키, 한글 UTF-8 값이 손실 없이 복원된다.
- **SC-004**: 4종 백엔드에서 `UpdateMetadata` 수행 후 본문, `Checksums.SHA256`, (Azure) `Checksums.MD5`가 손상되지 않는다.
- **SC-005**: `strict` 모드는 미지원 `Expires`와 한도 초과 메타데이터를 각각 `ErrMetadataInvalid`, `ErrMetadataTooLarge`로 차단한다.

## 가정

- Phase 8 PR #10 병합 후 단독 브랜치·단독 PR로 구현한다.
- 기존 `Phase 9`(이어받기·이어올리기)와 `Phase 10`(델타 업로드) 명세는 각각 `Phase 10`, `Phase 11`로 순번을 조정한다.

## 비목표

- S3 Object Tagging(`PutObjectTagging`) 및 Azure Blob Index Tags API 연동.
- 대용량 단일 파일 Resume 이어받기·이어올리기(Phase 10) 및 블록·파트 델타 업로드(Phase 11).

## 변경 범위

- **수정해도 되는 곳:** `pkg/ossfs/`, `pkg/ossfs/driver/{memory,s3,azblob,gcs}/`, `internal/migrate/`, `internal/app/`, `internal/i18n/locales/`, `cmd/oss/cmd/`, `test/integration/`, `ARCHITECTURE.md`, `README.md`, `docs/ROADMAP.md`, `docs/specs/phase{9,10,11}-*.md`
- **건드리면 안 되는 곳:** `pkg/ossfs` 루트 패키지의 표준 라이브러리 단독 의존성, `docs/local/`
- **종료 조건:** `go vet ./...`, `go test -race ./...`, 3개 OS 크로스 빌드, 4종 Docker 통합 테스트 통과
