# 기능 명세: Phase 14 웹·데스크톱·TUI 기능 연동

- 상태: 완료
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

Phase 8~12에서 CLI와 코어에 추가된 공용 필터, 3계층 메타데이터 편집(`meta get/set`), 미완료 멀티파트 조회·정리, 마이그레이션 `--metadata-mode`, 업로드 `--resume`/`--delta`/`--chunking` 옵션이 API 서버(`internal/server`), 웹·데스크톱 UI(`web/`, `desktop/`), TUI(`internal/tui`)에는 아직 노출되지 않았다.

## 요구사항 (필수)

- **FR-001**: `internal/app` 및 `internal/server`에 메타데이터 조회·수정, 미완료 멀티파트 목록·정리, 마이그레이션 `metadataMode` API를 추가해야 한다.
- **FR-002**: `web/` 및 `desktop/` 공용 UI에서 3계층 메타데이터 편집, 멀티파트 정리, 마이그레이션 필터·`metadataMode` 옵션을 제공해야 한다.
- **FR-003**: `internal/tui`에서 선택 객체의 3계층 메타데이터 상세 패널을 표시하고 인플레이스 조회를 지원해야 한다.
- **FR-004**: 모든 새 UI 문자열은 `en`/`ko` 다국어 규칙을 준수해야 한다.

## 구현 요약

- `internal/app`: `MultipartCleanResult`, `ListMultipartUploads`, `AbortMultipartUpload`, `CleanMultipartUploads` 추가.
- `internal/server`: `PATCH /api/profiles/:profile/metadata`, `GET/DELETE /api/profiles/:profile/multiparts`, `POST /api/profiles/:profile/multiparts/clean` 추가 및 CORS 허용 메서드에 `PUT, PATCH` 추가.
- `desktop`: `UpdateObjectMetadata`, `ListMultipartUploads`, `AbortMultipartUpload`, `CleanMultipartUploads` Wails 바인딩 추가.
- `web`: `OssApiClient`(`HttpApiClient`·`WailsApiClient`) 확장, 인스펙터 3계층 메타데이터 편집 UI, 미완료 멀티파트 조회·정리 모달, 마이그레이션 `metadataMode`·필터(`includePrefixes`/`includeSuffixes`/`include`) 입력 추가.
- `internal/tui`: `i` 키 인플레이스 `Stat` 조회(`statLoadedMsg`) 및 우측 상세 패널 3계층 메타데이터(시스템·운영·사용자) 렌더링 추가.
- 다국어 카탈로그(`internal/i18n/locales/{en,ko}.json`, `web/src/locales/{en,ko}.json`) 키 집합 동기화.

## 비고

- 업로드 `--resume`/`--delta`/`--chunking` 옵션은 로컬 파일 경로·체크포인트 파일시스템 접근이 필요한 CLI 중심 옵션으로, 본 단계의 웹·데스크톱·TUI UI에서는 메타데이터·필터·멀티파트·`metadataMode` 연동을 우선 제공한다.

## 가정

- Phase 13 병합 후 단독 브랜치·단독 PR로 구현한다.
