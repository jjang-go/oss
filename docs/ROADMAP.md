# OSS 프로젝트 로드맵

- 작성일: 2026-12-28
- 마지막 점검: 2026-12-30

## 비전

여러 CSP의 Object Storage(AWS S3, S3 호환 스토리지 및 향후 GCS, Azure Blob 등)를 **단일 코어 라이브러리(`pkg/ossfs`)** 위에 올려 CLI, TUI, 웹, 데스크톱 앱, OS 파일 탐색기 마운트까지 일관된 인터페이스로 관리하는 모노레포 프로젝트다.

## 아키텍처 원칙

1. **코어 독립성**: `pkg/ossfs`는 순수 Go 패키지로 유지하며 CLI(`cobra`/`viper`), TUI(`bubbletea`), HTTP(`echo/v5`), 데스크톱(`wails`) 의존성을 갖지 않는다. 외부에서 단독 임포트해 재가공할 수 있어야 한다.
2. **얇은 서피스 어댑터**: 각 사용자 인터페이스(CLI, TUI, 웹, 데스크톱, 마운트)는 유스케이스를 중복 구현하지 않고 `pkg/ossfs`와 공용 서비스 계층을 호출하는 얇은 어댑터로 구성한다.
3. **최소 데이터 이동**: 업로드·다운로드·동기화는 SHA-256, 단일 파트 MD5 ETag, 멀티파트 ETag, 크기+수정 시각 순서의 계층적 비교 전략으로 변경된 파일만 전송한다.
4. **서버 무중계 우선 마이그레이션**: CSP 간 또는 리전 간 이전은 동일 CSP 서버사이드 복사 → 타겟 CSP 매니지드 Pull 오케스트레이션 → 클라우드 근접 워커 병렬 스트리밍 순으로 처리한다.
5. **SSoT 명세 관리**: 각 단계의 요구사항·시나리오·성공 기준은 `docs/specs/`의 명세 문서가 단일 진실 공급원(SSoT)이다. 미결 사항은 `[확인 필요: 질문]`으로 남긴다.

## 단계별 로드맵

| 단계 | 상태 | 목표 | 핵심 산출물 | 명세 |
| --- | --- | --- | --- | --- |
| **Phase 1 (MVP)** | 완료 | 공용 `pkg/ossfs` 코어 + AWS S3 / S3 호환 드라이버 + 증분 동기화 + CLI | `pkg/ossfs`, `driver/memory`, `driver/s3`, `internal/config`, `cmd/oss` | [phase1-core-cli.md](./specs/phase1-core-cli.md) |
| **Phase 2** | 완료 | Bubbletea TUI 및 무중계 우선 마이그레이션 엔진 + 영문 오류·zap·i18n 기반 | `internal/logging`, `internal/i18n`, `internal/migrate`, `internal/tui`, `oss migrate`, `oss tui` | [phase2-tui-migration.md](./specs/phase2-tui-migration.md) |
| **Phase 3** | 완료 | 웹 UI 및 Wails 데스크톱 앱 | `internal/app`, `internal/server`, `cmd/oss-server`(Echo v5), `web/`(React+Tailwind+shadcn/ui), `desktop/`(Wails) | [phase3-web-desktop.md](./specs/phase3-web-desktop.md) |
| **Phase 4** | 완료 | OS 파일 탐색기 마운트 | `internal/mount`, `cmd/oss-mount`(macOS·Linux·Windows WebDAV 브리지, 캐시·쓰기 버퍼·ETag 충돌 감지) | [phase4-mount.md](./specs/phase4-mount.md) |
| **Phase 5** | 완료 | 마이그레이션 엔진 고도화 (목적지 Pull 우선·출발지 Push 차선, 부분 이전, `URLPull`, 병렬 Range 멀티파트) | `pkg/ossfs`(`MultipartUploader`·`URLCopier`), `internal/migrate`(라우팅·필터·매니페스트 수명주기·병렬 스트리밍), `cmd/oss` 마이그레이션 플래그 | [phase5-advanced-migration.md](./specs/phase5-advanced-migration.md) |
| **Phase 6** | 완료 | Microsoft Azure Blob Storage 드라이버 및 `Put Blob/Block From URL` 무중계 연동 (단독 PR) | `pkg/ossfs/driver/azblob`, Azurite 통합 테스트 | [phase6-azure-blob.md](./specs/phase6-azure-blob.md) |
| **Phase 7** | 완료 | Google Cloud Storage 드라이버 및 Storage Transfer Service 매니지드 Pull 어댑터 (단독 PR) | `pkg/ossfs/driver/gcs`, `internal/migrate/sts`, `fake-gcs-server` 통합 테스트 | [phase7-gcp-gcs.md](./specs/phase7-gcp-gcs.md) |
| **Phase 8** | 완료 | `prefix`/`suffix`/`glob`/`keys` 공용 필터 및 `oss sync`·`oss migrate` 통합 (단독 PR) | `pkg/ossfs`(`Filter`, `CompiledFilter`), `sync`·`migrate` 서버사이드 List 최적화 및 `--delete` 범위 가드 | [phase8-unified-filter.md](./specs/phase8-unified-filter.md) |
| **Phase 9** | 완료 | 메타데이터 3계층·크로스 CSP 메타데이터 보존·`MetadataUpdater` (단독 PR) | `pkg/ossfs`(`SystemMetadata`, `MetadataMode`, `MetadataUpdater`), 4종 드라이버·`migrate`·`oss meta get/set` | [phase9-metadata.md](./specs/phase9-metadata.md) |
| **Phase 10** | 완료 | 대용량 단일 파일 바이트·파트 단위 이어받기 및 이어올리기 (단독 PR) | 다운로드 `.oss.part` Range Resume, 업로드 체크포인트(S3 `ListParts`·Azure `GetBlockList`·GCS 임시 파트), `oss multipart list/clean` | [phase10-resumable-transfer.md](./specs/phase10-resumable-transfer.md) |
| **Phase 11** | 완료 | 블록·파트 델타 업로드 (단독 PR) | `DeltaUploader` 선택 인터페이스 (Azure 블록 델타, S3 `UploadPartCopy`, GCS Append `Compose`), `oss cp/sync --delta` | [phase11-delta-upload.md](./specs/phase11-delta-upload.md) |
| **Phase 12** | 완료 | 가변 청크(CDC/FastCDC) 델타 업로드 (단독 PR) | Normalized FastCDC, 청크 인덱스 v2, 오프셋 비의존 블록/파트 재사용, `--chunking cdc` | [phase12-cdc-delta.md](./specs/phase12-cdc-delta.md) |
| **Phase 13** | 완료 | 인증·설정 보안 강화 (단독 PR) | 평문 `secret_key`/`session_token` 차단, CSP 네이티브 기본값 일원화, `oss auth check --all/--strict` | [phase13-auth-hardening.md](./specs/phase13-auth-hardening.md) |
| **Phase 14** | 완료 | 웹·데스크톱·TUI 기능 연동 (단독 PR) | 필터·메타데이터 편집·멀티파트 정리·`metadataMode` UI/API 노출 | [phase14-ui-integration.md](./specs/phase14-ui-integration.md) |
| **Phase 15** | 완료 | 추가 매니지드 마이그레이션 어댑터 (단독 PR) | AWS DataSync, Cloudflare R2 Super Slurper, Azure Storage Mover 어댑터 | [phase15-managed-adapters.md](./specs/phase15-managed-adapters.md) |
| **Phase 16** | 완료 | 실 클라우드 계정 E2E 검증 키트 (단독 PR) | AWS S3 / Azure Blob / GCP GCS 실계정 검증 체크리스트 및 E2E 하네스 | [phase16-cloud-e2e.md](./specs/phase16-cloud-e2e.md) |
| **Phase 17** | 완료 | Oracle Cloud (OCI Object Storage) 드라이버 (단독 PR) | `pkg/ossfs/driver/oci`, 네이티브 인증 프로브, PAR/WorkRequest 복사·멀티파트·메타데이터 갱신 | [phase17-oci-object-storage.md](./specs/phase17-oci-object-storage.md) |
| **Phase 18** | 완료 | IBM Cloud Object Storage (COS) v2 드라이버 (단독 PR) | `pkg/ossfs/driver/ibmcos` (`ibm-cos-sdk-go-v2`, IBM IAM OAuth 네이티브 인증 + HMAC Presign) | [phase18-ibm-cos.md](./specs/phase18-ibm-cos.md) |
| **Phase 19** | 계획 | OpenStack Swift 드라이버 (단독 PR) | `pkg/ossfs/driver/swift` (`gophercloud/v2`, Keystone v3 인증) | - |

## 의존 순서

```text
Phase 1 (pkg/ossfs + S3/S3-compat + 증분 sync + CLI)
   ├── Phase 2 (TUI + 마이그레이션 엔진)
   ├── Phase 3 (Echo v5 API + Web UI + Wails 앱)
   └── Phase 4 (OS 마운트 데몬)

Phase 2~4 완료
   └── Phase 5 (마이그레이션 라우팅·부분 이전·병렬 스트리밍 고도화)
          └── Phase 6 (Azure Blob 드라이버 + URLCopier 단독 PR)
                 └── Phase 7 (GCP GCS 드라이버 + STS 어댑터 단독 PR)
                        └── Phase 8 (prefix/suffix/glob/keys 공용 필터 단독 PR)
                               └── Phase 9 (메타데이터 3계층·MetadataUpdater 단독 PR)
                                      └── Phase 10 (대용량 Resume 이어받기·이어올리기 단독 PR)
                                             └── Phase 11 (블록·파트 델타 업로드 단독 PR)
                                                    └── Phase 12 (FastCDC 가변 청크 델타 단독 PR)
                                                           └── Phase 13 (인증·설정 보안 강화 단독 PR)
                                                                  └── Phase 14 (웹·데스크톱·TUI 연동 단독 PR)
                                                                         └── Phase 15 (추가 매니지드 어댑터 단독 PR)
                                                                                └── Phase 16 (실 클라우드 E2E 검증 키트 단독 PR)
```

Phase 5가 `MultipartUploader`, `URLCopier`, 목적지 Pull 우선 배치 매니페스트 규약을 확정해야 Phase 6(Azure)과 Phase 7(GCP)이 코어 수정 없이 각자 단독 PR로 붙을 수 있다.

## 디렉터리 구조

- `pkg/ossfs/`: 외부 재사용 가능한 Object Storage 공용 패키지 및 드라이버(`driver/memory`, `driver/s3`, `driver/azblob`, `driver/gcs`, `driver/oci`, `driver/ibmcos`)
- `internal/config/`: Viper 기반 프로파일·환경 변수 설정 로더
- `internal/secret/`: OS 키체인(`zalando/go-keyring`) 기반 크로스플랫폼 비밀값 저장소
- `internal/logging/`: `uber-go/zap` 기반 영문 구조화 로거
- `internal/i18n/`: `go-i18n/v2` 기반 다국어 메시지 카탈로그(`en`, `ko`)
- `internal/migrate/`: 무중계 우선 라우팅·부분 이전·병렬 멀티파트 스트리밍 마이그레이션 엔진 및 어댑터(`internal/migrate/sts`)
- `internal/tui/`: Bubbletea 기반 대화형 탐색기
- `internal/app/`: Echo v5 서버와 Wails 데스크톱 앱이 공유하는 애플리케이션 서비스 계층
- `internal/server/`: Echo v5 REST API 및 SSE 서버
- `internal/mount/`: VFS 캐시·쓰기 버퍼·ETag 충돌 감지 및 WebDAV 브리지
- `cmd/oss/`: Cobra CLI 진입점
- `cmd/oss-server/`: Echo v5 API 서버 진입점
- `cmd/oss-mount/`: OS 파일 탐색기 마운트 데몬 진입점
- `web/`: React + Tailwind + shadcn/ui 공용 웹·데스크톱 프론트엔드
- `desktop/`: Wails 데스크톱 앱 바인딩 및 진입점
- `test/`: `gofakeit` 테스트 데이터 생성기 및 MinIO·RustFS Docker 통합 테스트
- `docs/`: 로드맵 및 단계별 SSoT 기능 명세
