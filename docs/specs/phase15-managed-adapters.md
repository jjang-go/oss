# 기능 명세: Phase 15 추가 매니지드 마이그레이션 어댑터

- 상태: 완료
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

현재 `internal/migrate`는 GCP Storage Transfer Service(`sts`) 배치 어댑터만 구현돼 있다. AWS DataSync(양방향 Pull+Push), Cloudflare R2 Super Slurper(Pull), Azure Storage Mover(Pull) 어댑터를 추가해 멀티 클라우드 무중계 마이그레이션 범위를 넓혀야 한다.

## 요구사항 (필수)

- **FR-001**: `internal/migrate/datasync` 어댑터를 `ManagedBatchProvider`(`DirectionPull`/`DirectionPush`)로 구현해야 한다.
- **FR-002**: `internal/migrate/r2slurper` 어댑터를 Cloudflare R2 목적지 Pull 전용으로 구현해야 한다.
- **FR-003**: `internal/migrate/azmover` 어댑터를 Azure Blob 목적지 Pull 전용으로 구현해야 한다.
- **FR-004**: 외부 계정 없이 모의 HTTP/인터페이스 기반 단위 테스트로 라우팅 우선순위(목적지 Pull 우선 → 출발지 Push 차선)와 임시 매니페스트 정리를 검증해야 한다.

## 구현 요약

- `internal/migrate/datasync`: `NewPullProvider`, `NewPushProvider`, `RegisterAll`, `Client` 인터페이스 및 `ClientFactory` 주입 지원, 운영 모드 로컬 루프백 차단.
- `internal/migrate/r2slurper`: Cloudflare R2 Migration REST API 기반 Pull 전용 어댑터(`POST /accounts/{id}/r2/migration/jobs` → 폴링).
- `internal/migrate/azmover`: Azure Storage Mover ARM REST API 기반 Pull 전용 어댑터(`jobDefinitions` → `startJob` → `jobRuns` 폴링, `TokenProvider` 주입).
- `internal/migrate/managed_adapters_routing_test.go`: `sts`·`datasync`·`r2slurper`·`azmover` 동시 등록 시 목적지 Pull 우선 선택, Push 자동 폴백, 성공/실패 시 임시 매니페스트(`.oss-tmp/manifests/*.csv`) 자동 삭제 검증.

## 가정

- Phase 14 병합 후 단독 브랜치·단독 PR로 구현한다.
