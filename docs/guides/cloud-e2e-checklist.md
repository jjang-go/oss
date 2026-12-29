# 실 클라우드 계정 E2E 검증 체크리스트

MinIO, RustFS, Azurite, `fake-gcs-server` 에뮬레이터 통합 테스트와 별도로 실제 AWS S3, Azure Blob Storage, Google Cloud Storage 계정의 서명·헤더·권한·크로스 CSP 동작을 안전하게 점검하기 위한 opt-in 검증 가이드다.

> 보안 원칙: 모든 인증은 CSP 네이티브 자격 증명 체인(`auth_mode: native`)을 사용하며 정적 비밀키나 서비스 계정 키 파일 내용을 저장소·문서·YAML에 기록하지 않는다.

## 1. CSP별 최소 IAM / RBAC 권한

| CSP | 권장 역할 / 정책 | 필요한 작업 범위 |
| --- | --- | --- |
| **AWS S3** | 버킷 및 프리픽스(`<bucket>/<prefix>/*`) 한정 최소 IAM 정책 | `s3:ListBucket`, `s3:ListBucketMultipartUploads`, `s3:GetObject`, `s3:PutObject`, `s3:DeleteObject`, `s3:CopyObject`, `s3:AbortMultipartUpload`, `s3:ListMultipartUploadParts` |
| **Azure Blob Storage** | 컨테이너 범위 **Storage Blob Data Contributor** | 컨테이너 내 목록 조회, 읽기, 쓰기, 삭제, 메타데이터·HTTP 헤더 설정, 블록 목록 조회·커밋 |
| **Google Cloud Storage** | 버킷 범위 **Storage Object Admin** (또는 Object User + Viewer) | 버킷 내 객체 생성·조회·수정·삭제, `Compose` 병합, 임시 파트 정리 |

## 2. 네이티브 인증 사전 준비

```sh
# AWS SSO 또는 기본 프로파일 로그인
aws sso login --profile <AWS_PROFILE>

# Azure CLI 로그인
az login

# GCP Application Default Credentials 로그인
gcloud auth application-default login

# 로컬 인증 준비 상태 일괄 점검
./bin/oss auth check --all --strict
```

## 3. 환경 변수 설정

실행할 CSP만 지정하면 해당 타깃에 대해서만 스위트가 활성화된다. 모든 변수를 비워 두면 테스트는 자동으로 건너뛴다(`Skip`).

| 구분 | 환경 변수 | 필수 여부 | 설명 |
| --- | --- | --- | --- |
| AWS | `OSS_E2E_AWS_BUCKET` | AWS 실행 시 필수 | 테스트용 S3 버킷 이름 |
| AWS | `OSS_E2E_AWS_REGION` | AWS 실행 시 필수 | S3 버킷 리전 (예: `ap-northeast-2`) |
| AWS | `OSS_E2E_AWS_PROFILE` | 선택 | AWS 공유 설정 프로파일 이름 |
| Azure | `OSS_E2E_AZURE_ACCOUNT` | Azure 실행 시 필수 | Azure Storage 계정 이름 |
| Azure | `OSS_E2E_AZURE_CONTAINER` | Azure 실행 시 필수 | 테스트용 Blob 컨테이너 이름 |
| GCP | `OSS_E2E_GCS_BUCKET` | GCP 실행 시 필수 | 테스트용 GCS 버킷 이름 |
| GCP | `OSS_E2E_GCS_PROJECT` | GCP 실행 시 필수 | GCP 프로젝트 ID |
| 공통 | `OSS_E2E_PREFIX` | 선택 | 테스트 객체 격리 프리픽스 (기본값: `oss-e2e`) |

## 4. 실행 명령

```sh
# 예: AWS S3만 검증
OSS_E2E_AWS_BUCKET=my-e2e-bucket \
OSS_E2E_AWS_REGION=ap-northeast-2 \
go test -v -tags=cloud_e2e ./test/integration -run TestCloudE2E

# 예: AWS + Azure + GCP 전체 및 크로스 CSP 마이그레이션 검증
OSS_E2E_AWS_BUCKET=my-e2e-bucket \
OSS_E2E_AWS_REGION=ap-northeast-2 \
OSS_E2E_AZURE_ACCOUNT=mye2eaccount \
OSS_E2E_AZURE_CONTAINER=my-e2e-container \
OSS_E2E_GCS_BUCKET=my-e2e-gcs-bucket \
OSS_E2E_GCS_PROJECT=my-gcp-project \
go test -v -tags=cloud_e2e ./test/integration -run TestCloudE2E
```

### 검증 항목

1. `TestCRUDAndChecksum`: Put / Stat / Get / Delete 및 SHA-256 무결성 확인
2. `TestMetadata3Tier`: 시스템 헤더·사용자 지정 메타데이터 업로드 및 `UpdateMetadata` 수정·삭제
3. `TestUnifiedFilter`: `prefix` / `suffix` / `glob` 공용 필터 기반 동기화
4. `TestResumeAndMultipart`: Range 이어받기 다운로드와 미완료 멀티파트 목록 조회·중단
5. `TestDeltaAndFastCDC`: 고정 청크 및 FastCDC 가변 청크 델타 업로드
6. `TestCrossCSPMigration`: 2개 이상 CSP 활성 시 크로스 CSP 마이그레이션 및 메타데이터 보존 확인

## 5. 정리 절차

### 자동 정리
- 테스트는 매 실행마다 고유 `runID` 하위 경로(`<OSS_E2E_PREFIX>/<runID>/`)에만 객체를 생성한다.
- `TearDownSuite`가 각 활성 CSP에서 해당 프리픽스의 모든 객체와 미완료 멀티파트 업로드를 자동으로 삭제·중단한다.

### 수동 확인(비정상 강제 종료 시)
```sh
# 잔여 미완료 멀티파트 세션 확인 및 정리
./bin/oss multipart list --prefix oss-e2e/
./bin/oss multipart clean --prefix oss-e2e/ --older-than 1h

# 잔여 테스트 객체 확인 및 삭제
./bin/oss ls oss-e2e/ --recursive
./bin/oss rm --prefix oss-e2e/
```
