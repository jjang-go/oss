# 기능 명세: Phase 17 Oracle Cloud (OCI Object Storage) 드라이버

- 상태: 완료
- 작성일: 2026-12-30
- 관련 이슈: 없음

## 문제 (필수)

AWS S3/호환, Azure Blob, Google Cloud Storage에 이어 글로벌 Tier 1 CSP인 Oracle Cloud Infrastructure(OCI) Object Storage를 S3 호환 수동 발급 키(Customer Secret Key) 없이 네이티브 인증(`~/.oci/config`, Resource/Instance Principal)과 고유 API(Namespace 자동 조회, WorkRequest 복사, PAR 사전 서명 URL)로 지원해야 한다.

## 요구사항 (필수)

- **FR-001**: `pkg/ossfs/driver/oci` 패키지는 공식 `github.com/oracle/oci-go-sdk/v65/objectstorage`를 사용해 `ossfs.Store`를 구현해야 한다.
- **FR-002**: `Namespace` 미지정 시 `GetNamespace`로 자동 조회하고, `auth_mode: native`를 기본으로 해석해야 한다.
- **FR-003**: 선택 기능 `ServerSideCopier`(`CopyObject` + WorkRequest 폴링), `BatchDeleter`, `MultipartUploader`, `MultipartLister`, `MetadataUpdater`(자기 복사 + `oss-sha256` 보존), `Presigner`(PAR)를 구현해야 한다.
- **FR-004**: `pkg/ossfs.LimitsForDriver("oci")`, `internal/config`(`namespace`, `config_profile`, `ProbeNativeAuth`), 4개 진입점(`cmd/oss`, `cmd/oss-server`, `cmd/oss-mount`, `desktop`), `web/` 배지에 연동해야 한다.

## 시나리오 (Given/When/Then)

- **SC-001**: Given `oci` 드라이버와 모의 HTTP 서버, When `Put`/`Stat`/`Get`/`List`/`Delete`를 호출하면, Then 3계층 메타데이터(한글 값 가역 인코딩·`oss-sha256` 분리)와 체크섬이 보존되고 404 삭제는 성공한다.
- **SC-002**: Given 이미 존재하는 OCI 객체, When `UpdateMetadata`로 사용자 키를 변경·삭제하면, Then `CopyObject` 자기 복사와 WorkRequest 완료 대기 후 `oss-sha256`이 유지된다.
- **SC-003**: Given `oci` 프로파일 설정, When `EffectiveAuthMode()`와 `ProbeNativeAuth()`를 호출하면, Then 기본 `native` 모드와 `OCI_CONFIG_FILE`/`~/.oci/config` 준비 상태를 반환한다.

## 비목표

- 실 OCI 클라우드 계정 통합 실행은 계정 미제공 상태로 범위에서 제외한다.
