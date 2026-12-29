# 기능 명세: Phase 16 실 클라우드 계정 E2E 검증 키트

- 상태: 완료
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

MinIO, RustFS, Azurite, `fake-gcs-server` 에뮬레이터 통합 테스트는 모두 통과했으나 실제 AWS S3, Azure Blob Storage, Google Cloud Storage 프로덕션 API의 미세한 차이(서명, 헤더, 권한, 매니지드 전송)는 사용자가 실계정으로 검증할 수 있는 표준 체크리스트와 안전한 opt-in 하네스가 필요하다.

## 요구사항 (필수)

- **FR-001**: `docs/guides/cloud-e2e-checklist.md`에 CSP별 최소 IAM/RBAC 권한, 네이티브 인증 준비, 실행 명령, 정리 절차를 문서화해야 한다.
- **FR-002**: `test/integration/cloud_e2e_test.go`(`//go:build cloud_e2e`)로 환경 변수 지정 시에만 실행되는 실계정 CRUD·메타데이터·필터·Resume·Delta·크로스 CSP 검증 스위트를 제공해야 한다.
- **FR-003**: 모든 테스트 객체는 고유 runID 프리픽스 아래 생성하고 `TearDownSuite`에서 잔여 객체·미완료 세션을 자동 정리해야 한다.

## 구현 요약

- `docs/guides/cloud-e2e-checklist.md`: AWS/Azure/GCP 최소 권한, 네이티브 로그인 절차, 환경 변수 표, 실행 명령 및 자동/수동 정리 가이드 작성.
- `test/integration/cloud_e2e_test.go`: `//go:build cloud_e2e` 태그로 격리된 `testify/suite` 기반 `CloudE2ESuite` 구현(환경 변수 미설정 시 자동 `Skip`, `runID` 프리픽스 격리 및 `TearDownSuite` 자동 정리).

## 가정

- Phase 15 병합 후 단독 브랜치·단독 PR로 구현한다.
