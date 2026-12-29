# 기능 명세: Phase 14 웹·데스크톱·TUI 기능 연동

- 상태: 계획
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

Phase 8~12에서 CLI와 코어에 추가된 공용 필터, 3계층 메타데이터 편집(`meta get/set`), 미완료 멀티파트 조회·정리, 마이그레이션 `--metadata-mode`, 업로드 `--resume`/`--delta`/`--chunking` 옵션이 API 서버(`internal/server`), 웹·데스크톱 UI(`web/`, `desktop/`), TUI(`internal/tui`)에는 아직 노출되지 않았다.

## 요구사항 (필수)

- **FR-001**: `internal/app` 및 `internal/server`에 메타데이터 조회·수정, 미완료 멀티파트 목록·정리, 마이그레이션 `metadataMode` API를 추가해야 한다.
- **FR-002**: `web/` 및 `desktop/` 공용 UI에서 3계층 메타데이터 편집, 멀티파트 정리, 마이그레이션 필터·`metadataMode` 옵션을 제공해야 한다.
- **FR-003**: `internal/tui`에서 선택 객체의 3계층 메타데이터 상세 패널을 표시하고 인플레이스 조회를 지원해야 한다.
- **FR-004**: 모든 새 UI 문자열은 `en`/`ko` 다국어 규칙을 준수해야 한다.

## 가정

- Phase 13 병합 후 단독 브랜치·단독 PR로 구현한다.
