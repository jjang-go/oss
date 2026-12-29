# 기능 명세: Phase 12 가변 청크(CDC/FastCDC) 델타 업로드

- 상태: 완료
- 작성일: 2026-12-29
- 관련 이슈: 없음

## 문제 (필수)

Phase 11의 고정 크기 청크 델타 업로드는 파일 앞부분에 1바이트라도 삽입되거나 삭제되면 모든 후속 청크 경계가 밀려 재사용률이 0%로 떨어진다. 데이터 내용 기반의 가변 청크(Content-Defined Chunking, FastCDC) 분할과 오프셋 비의존 해시 매칭을 도입해 앞부분 삽입·삭제가 발생해도 변경되지 않은 대다수 청크를 서버 내부에서 재사용해야 한다.

## 사용자 시나리오 (필수)

### 시나리오 1 - Azure Blob 앞부분 삽입·삭제 시 CDC 블록 재사용 (P1)

사용자가 Azure Blob에 CDC 모드로 올린 파일 앞부분에 바이트를 삽입하거나 삭제한 뒤 재업로드하면, 경계가 다시 동기화된 뒤 대부분의 기존 커밋 블록을 재사용한다.

**우선순위 이유:** Azure Block Blob은 512 KiB~2 MiB 가변 블록 크기를 자유롭게 섞어 커밋할 수 있어 FastCDC 재사용 효율이 가장 높다.

**독립 검증 방법:** Azurite 통합 테스트에서 16 MiB 의사난수 파일 앞부분에 137B 삽입·4 KiB 삭제 후 `PutDelta` 재사용량과 최종 SHA-256을 검증한다.

**수용 시나리오:**

1. **Given** `ChunkingCDC`로 업로드된 16 MiB Azure Blob이 있을 때, **When** 파일 앞부분에 137바이트를 삽입해 재업로드하면, **Then** `UsedDelta == true`, `BytesReused >= 10 MiB`이며 최종 SHA-256이 원본과 일치한다.
2. **Given** 동일 블롭에서 앞부분 4096바이트를 삭제해 재업로드하면, **Then** `UsedDelta == true`, `BytesReused >= 10 MiB`이며 최종 SHA-256이 일치한다.

### 시나리오 2 - AWS S3 / S3 호환 시프트된 `UploadPartCopy` CDC 재사용 (P1)

사용자가 S3에 CDC 모드(`MinSize=5 MiB, AvgSize=6 MiB, MaxSize=8 MiB`)로 올린 대용량 파일 앞부분에 바이트가 삽입된 뒤 재업로드하면, 오프셋이 밀린 기존 5 MiB+ 파트를 원래 오프셋에서 `UploadPartCopy`로 서버 내부 복사한다.

**우선순위 이유:** S3 최소 파트 크기(5 MiB) 제약을 지키면서도 대용량 아카이브·이미지 앞부분 변경의 재전송량을 크게 줄인다.

**독립 검증 방법:** MinIO·RustFS 통합 테스트에서 28 MiB 의사난수 파일 앞부분 256바이트 삽입 후 재사용량과 최종 SHA-256을 검증한다.

**수용 시나리오:**

1. **Given** CDC 청크 인덱스 v2(`oss-internal-chunks`)가 저장된 28 MiB S3 객체가 있을 때, **When** 앞부분 256바이트를 삽입해 CDC 재업로드하면, **Then** 밀린 5 MiB+ 파트를 원래 바이트 범위로 `UploadPartCopy` 재사용해 `BytesReused >= 10 MiB`이고 최종 SHA-256이 일치한다.

### 시나리오 3 - GCP GCS 끝부분 Append 및 앞부분 삽입 폴백 (P2)

GCS는 `Compose`에서 기존 객체 중간 바이트 슬라이싱을 지원하지 않으므로, CDC 옵션이 주어져도 끝부분 Append는 `Compose`로 처리하고 앞부분 삽입·중간 수정은 안전하게 일반 전체 업로드로 폴백한다.

**독립 검증 방법:** `fake-gcs-server` 통합 테스트에서 Append 재사용과 앞부분 137B 삽입 폴백을 모두 검증한다.

## 요구사항 (필수)

- **FR-001**: `pkg/ossfs`는 표준 라이브러리만으로 Normalized FastCDC 분할기(`ComputeCDCChunks`), `ChunkingMode`(`fixed`/`cdc`), `CDCConfig`를 제공해야 한다.
- **FR-002**: 청크 인덱스 v2(`EncodeChunkIndexV2`/`DecodeChunkIndexV2`)는 기존 고정 청크 포맷과 `cdc:<min>:<avg>:<max>;...` 포맷을 모두 지원해야 한다.
- **FR-003**: `azblob`은 오프셋 비의존 내용 해시 Block ID로 가변 청크를 재사용해야 한다.
- **FR-004**: `s3`/`s3-compat`은 `MinSize >= 5 MiB`를 보장하며 해시 맵 기반으로 이동된 원격 바이트 범위를 `UploadPartCopy`로 재사용해야 한다.
- **FR-005**: CLI는 `--chunking fixed|cdc` 플래그를 제공하며, `--chunking cdc` 지정 시 `--delta`를 자동 활성화해야 한다.

## 성공 기준 (필수)

- **SC-001**: 8 MiB 고엔트로피 의사난수 데이터에서 1B 삽입·137B 삽입·4 KiB 삭제 후 FastCDC 청크 재사용률이 70% 이상이다.
- **SC-002**: Azurite 16 MiB CDC 앞부분 137B 삽입 및 4 KiB 삭제 재업로드 시 `BytesReused >= 10 MiB`, 최종 SHA-256이 일치한다.
- **SC-003**: MinIO·RustFS 28 MiB CDC 앞부분 256B 삽입 재업로드 시 `BytesReused >= 10 MiB`, 최종 SHA-256이 일치한다.
- **SC-004**: `fake-gcs-server`에서 CDC Append는 재사용하고 앞부분 삽입은 안전하게 폴백한다.

## 가정

- Phase 11 PR #13 병합 후 단독 브랜치·단독 PR로 구현한다.
- 기본 청킹 모드는 하위 호환을 위해 `fixed`로 유지한다.

## 비목표

- 외부 압축/중복 제거 전용 DB 구축.
- 인증·설정 보안 강화(Phase 13) 및 UI 연동(Phase 14).

## 변경 범위

- **수정해도 되는 곳:** `pkg/ossfs/`, `pkg/ossfs/driver/{memory,s3,azblob,gcs}/`, `cmd/oss/cmd/`, `test/integration/`, `ARCHITECTURE.md`, `README.md`, `docs/ROADMAP.md`, `docs/specs/phase12-cdc-delta.md`
- **건드리면 안 되는 곳:** `pkg/ossfs` 루트 패키지의 표준 라이브러리 단독 의존성, `docs/local/`
- **종료 조건:** `go vet ./...`, `go test -race ./...`, 3개 OS 크로스 빌드, 4종 Docker 통합 테스트 통과
