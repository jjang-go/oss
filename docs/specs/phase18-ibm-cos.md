# 기능 명세: Phase 18 IBM Cloud Object Storage (COS) v2 드라이버

- 상태: 완료
- 작성일: 2026-12-30
- 관련 이슈: 없음

## 문제 (필수)

표준 `s3-compat` 모드에서는 IBM COS에 대해 별도 HMAC 키를 수동 발급해야 한다. 글로벌 금융·엔터프라이즈 환경에서 널리 쓰이는 IBM IAM OAuth(API Key + `service_instance_id`) 네이티브 인증을 공식 `ibm-cos-sdk-go-v2`로 직접 지원해야 한다.

## 요구사항 (필수)

- **FR-001**: `pkg/ossfs/driver/ibmcos` 패키지는 공식 `github.com/IBM/ibm-cos-sdk-go-v2`를 사용해 `ossfs.Store`를 구현해야 한다.
- **FR-002**: `native`(환경 변수 IBM IAM API Key + `service_instance_id`, 또는 HMAC 폴백), `env`/`keyring`/`static` 인증을 모두 지원하고, HMAC 모드에서만 `Presigner`를 활성화해야 한다.
- **FR-003**: 선택 기능 `ServerSideCopier`, `BatchDeleter`, `MultipartUploader`, `MultipartLister`, `MetadataUpdater`(`oss-sha256` 보존), `Presigner`(HMAC 전용 + `CanPresign()`)를 구현해야 한다.
- **FR-004**: `pkg/ossfs.LimitsForDriver("ibmcos")`, `internal/config`(`service_instance_id`, `ibmcos` 기본 `native` 모드, `ProbeNativeAuth`), 4개 진입점, `web/` 배지에 연동해야 한다.

## 시나리오 (Given/When/Then)

- **SC-001**: Given IBM IAM OAuth 모의 토큰 서버와 COS 모의 S3 서버, When `Put`/`Stat`/`Get`/`List`/`Delete`를 호출하면, Then IAM 토큰을 교환해 `Bearer` 헤더로 인증하고 3계층 메타데이터(한글 값 가역 인코딩·`oss-sha256` 분리)가 보존된다.
- **SC-002**: Given HMAC 자격 증명으로 열린 `ibmcos` 스토어, When `PresignGet`을 호출하면, Then SigV4 사전 서명 URL을 반환하고 IAM OAuth 전용 모드에서는 `ossfs.ErrNotSupported`를 반환한다.
- **SC-003**: Given `ibmcos` 프로파일 설정, When `EffectiveAuthMode()`와 `ProbeNativeAuth()`를 호출하면, Then 기본 `native` 모드와 `IBMCLOUD_API_KEY` 준비 상태를 반환한다.

## 비목표

- 실 IBM Cloud 계정 통합 실행은 계정 미제공 상태로 범위에서 제외한다.
