# 기능 명세: Phase 3 웹 UI 및 Wails 데스크톱 앱

- 상태: 완료
- 작성일: 2026-12-28
- 마지막 점검: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

CLI와 TUI에 익숙하지 않은 사용자나 브라우저·데스크톱 환경에서 드래그 앤 드롭, 미리보기, 전송 큐 관리, 프로파일 편집을 하고 싶은 사용자를 위해 그래픽 인터페이스가 필요하다. 웹과 데스크톱 앱의 UI를 따로 만들면 유지보수 비용이 두 배로 늘어나므로 단일 프론트엔드를 공유해야 한다.

## 사용자 시나리오 (필수)

### 시나리오 1 - Echo v5 기반 API 서버 및 웹 파일 관리자 (P1)

사용자는 로컬 또는 사내 서버에서 `oss-server`를 실행하고, 브라우저에서 React + Tailwind + shadcn/ui 웹 UI로 버킷 탐색, 업로드/다운로드, 미리보기, 동기화/마이그레이션 진행률 확인을 수행한다.

**우선순위 이유:** 웹과 데스크톱 앱이 공유할 UI와 API 계약을 먼저 확립해야 한다.

**독립 검증 방법:** Echo v5 핸들러 통합 테스트와 웹 프론트엔드 빌드·E2E 테스트로 검증한다.

**수용 시나리오:**

1. **Given** `oss-server`가 실행 중일 때, **When** 웹 UI에서 프로파일을 선택해 버킷 목록과 객체를 조회하면, **Then** REST API 응답으로 탐색기와 메타데이터 패널이 갱신된다.
2. **Given** 동기화나 마이그레이션 작업이 시작되었을 때, **When** 클라이언트가 SSE 진행률 스트림을 구독하면, **Then** 작업 상태, 전송 바이트, 절감 바이트가 실시간으로 반영된다.

### 시나리오 2 - 동일 React UI를 재사용하는 Wails 데스크톱 앱 (P2)

사용자는 별도의 서버 프로세스를 수동 실행하지 않고 Wails 데스크톱 앱을 열어 동일한 React + Tailwind + shadcn/ui 화면으로 Object Storage를 관리한다.

**우선순위 이유:** 웹과 동일한 UI 자산을 재사용해 네이티브 패키징과 로컬 파일 접근 경험을 제공한다.

**독립 검증 방법:** 데이터 호출 어댑터를 HTTP 클라이언트와 Wails 바인딩으로 교체해 동일 화면 컴포넌트가 동작하는지 검증한다.

**수용 시나리오:**

1. **Given** `web/`의 프론트엔드 빌드가 준비되어 있을 때, **When** `desktop/`을 Wails로 빌드·실행하면, **Then** HTTP 서버 없이 Wails 바인딩을 통해 `pkg/ossfs`와 동일한 기능을 수행한다.

### 엣지 케이스

- `oss-server`를 원격에 노출할 때는 인증·CORS·CSRF 및 비밀키 마스킹 정책을 반드시 적용해야 한다.
- 브라우저에서 순수 gRPC는 별도 프록시가 필요하므로 기본 웹 통신은 Echo v5 REST + SSE로 시작한다.
- 대용량 파일 다운로드는 서버 메모리에 전체 적재하지 않고 스트리밍 응답으로 전달한다.

## 요구사항 (필수)

- **FR-001**: `cmd/oss-server`는 Echo v5(`github.com/labstack/echo/v5`) 기반으로 REST API와 SSE 진행률 스트림을 제공해야 한다.
- **FR-002**: 도메인 패키지와 `pkg/ossfs`는 Echo v5 타입(`*echo.Context`)을 임포트하지 않아야 한다.
- **FR-003**: `web/`은 React, Tailwind CSS, shadcn/ui로 구성하고 데이터 계층을 인터페이스로 추상화해 HTTP와 Wails 바인딩 양쪽에서 동일 UI를 재사용할 수 있어야 한다.
- **FR-004**: `desktop/`은 Wails를 사용해 `web/` 빌드 자산을 임베딩하고 로컬 OS 파일 선택 다이얼로그와 연동해야 한다.
- **FR-005**: 기본 웹 통신은 Echo v5 REST + SSE로 단일화하고, gRPC/ConnectRPC 병행 노출은 후속 필요 시 검토한다.
- **FR-006**: `oss-server`는 기본으로 `127.0.0.1:8080` 로컬 바인딩 + 기동 시 자동 생성 Bearer 토큰 인증(헤더 또는 SSE/다운로드용 `?token=`)을 사용한다. 원격 OIDC/SSO는 후속 확장으로 둔다.
- **FR-007**: `web/`은 Vite 6 + React 19 + TypeScript + Tailwind CSS v4 + shadcn/ui 스타일 컴포넌트로 구성하며 Node 24 / npm 환경에서 빌드한다.

## 성공 기준 (필수)

- **SC-001**: 웹과 Wails 데스크톱 앱이 동일한 `web/src/` UI 컴포넌트를 수정 없이 공유한다.
- **SC-002**: `oss-server` API 응답과 로그 어디에도 `SecretKey`, `SessionToken` 원문이 노출되지 않는다.
- **SC-003**: 업로드/다운로드/동기화 진행률이 SSE 또는 Wails 이벤트를 통해 지연 없이 UI에 반영된다.

## 가정

- Phase 1의 `pkg/ossfs`, `internal/config`와 Phase 2의 마이그레이션 서비스를 재사용한다.
- Echo v5는 `log/slog` 및 구조체 `*echo.Context` 기반으로 작성한다.

## 비목표

- OS 파일 탐색기 마운트(Phase 4).
- 멀티 테넌트 SaaS 호스팅 및 과금 기능.

## 변경 범위

- **수정해도 되는 곳:** `cmd/oss-server/`, `web/`, `desktop/`, `internal/server/`, `docs/specs/phase3-web-desktop.md`
- **건드리면 안 되는 곳:** `pkg/ossfs`의 웹/데스크톱 의존성 격리 원칙
- **종료 조건:** API 통합 테스트, 웹 빌드, Wails 빌드 및 수동 UI 점검 완료
