# 기능 명세: Phase 13 인증·설정 보안 강화

- 상태: 계획
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

Phase 1 초기 스캐폴딩의 `access_key`, `secret_key`, `session_token` 평문 YAML 필드가 하위 호환 때문에 남아 있어, 사용자가 설정 파일에 비밀키를 직접 적도록 오해할 수 있다. AWS·Azure·GCP는 각 CSP 네이티브 인증을 기본값으로 강제하고, S3 호환 등은 OS 키체인(`keyring://`) 또는 환경 변수(`*_env`) 참조만 허용하도록 보안을 일원화해야 한다.

## 요구사항 (필수)

- **FR-001**: `config.Load`에서 `oss.yaml` 평문 `secret_key`/`session_token`을 기본적으로 거부하고, 명시적 비권장 플래그 또는 테스트 전용 경로로만 허용해야 한다.
- **FR-002**: AWS(`s3`), Azure(`azblob`), GCP(`gcs`) 프로파일에서 `auth_mode`가 비어 있으면 자동으로 `native`로 결정해야 한다.
- **FR-003**: `oss auth check`는 각 CSP 네이티브 인증 상태 점검과 로그인 안내(`aws sso login`, `az login`, `gcloud auth application-default login`)를 제공해야 한다.
- **FR-004**: `README.md`와 설정 예시를 평문 키 없는 형태로 정리해야 한다.

## 가정

- Phase 12 병합 후 단독 브랜치·단독 PR로 구현한다.
