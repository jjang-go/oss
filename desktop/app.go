// Package main은 Wails 데스크톱 앱이 웹과 동일한 React UI를 구동하기 위한 바인딩 계층이다.
package main

import (
	"context"
	"time"

	"github.com/jjang-go/oss/internal/app"
	"github.com/jjang-go/oss/internal/i18n"
	"github.com/jjang-go/oss/pkg/ossfs"
)

// App은 Wails 프론트엔드(window.go.main.App)에 노출되는 바인딩 구조체다.
// 내부적으로 Echo v5 서버와 동일한 *app.Service를 호출해 비즈니스 로직 중복을 막는다.
type App struct {
	ctx    context.Context
	svc    *app.Service
	emitFn func(event string, data any)
}

// NewApp은 *app.Service를 감싼 Wails App 바인딩을 생성한다.
func NewApp(svc *app.Service, emitFn func(event string, data any)) *App {
	return &App{
		ctx:    context.Background(),
		svc:    svc,
		emitFn: emitFn,
	}
}

// startup은 Wails 런타임이 시작될 때 호출되며 실시간 작업 이벤트를 프론트엔드로 전달한다.
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	ch, cancel := a.svc.SubscribeEvents()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				if a.emitFn != nil {
					a.emitFn("oss:job_event", ev)
				}
			}
		}
	}()
}

// SupportedLanguages는 내장된 언어 코드 목록을 반환한다.
func (a *App) SupportedLanguages() []string {
	return i18n.SupportedLanguages()
}

// ListProfiles는 비밀값이 제외된 프로파일 목록을 반환한다.
func (a *App) ListProfiles() ([]app.ProfileSummary, error) {
	return a.svc.ListProfiles()
}

// ListObjects는 지정 프로파일의 객체 목록을 반환한다.
func (a *App) ListObjects(profile, prefix string, recursive bool, limit int) (ossfs.ListPage, error) {
	return a.svc.ListObjects(a.ctx, profile, prefix, recursive, limit)
}

// StatObject는 단일 객체 메타데이터와 체크섬을 반환한다.
func (a *App) StatObject(profile, key string) (ossfs.ObjectInfo, error) {
	return a.svc.StatObject(a.ctx, profile, key)
}

// DeleteObject는 지정한 키의 객체를 삭제한다.
func (a *App) DeleteObject(profile, key string) error {
	return a.svc.DeleteObject(a.ctx, profile, key)
}

// DeleteObjects는 지정한 여러 객체를 일괄 삭제한다.
func (a *App) DeleteObjects(profile string, keys []string) (app.BatchDeleteResult, error) {
	return a.svc.DeleteObjects(a.ctx, profile, keys)
}

// CopyObject는 동일 프로파일 내에서 서버사이드 복사를 수행한다.
func (a *App) CopyObject(profile, srcKey, dstKey string) (ossfs.ObjectInfo, error) {
	return a.svc.CopyObject(a.ctx, profile, srcKey, dstKey)
}

// UpdateObjectMetadata는 본문 재업로드 없이 객체의 시스템·사용자 메타데이터를 갱신한다.
func (a *App) UpdateObjectMetadata(profile, key string, opts ossfs.MetadataUpdateOptions) (ossfs.ObjectInfo, error) {
	return a.svc.UpdateObjectMetadata(a.ctx, profile, key, opts)
}

// ListMultipartUploads는 미완료 멀티파트 업로드 세션 목록을 반환한다.
func (a *App) ListMultipartUploads(profile, prefix string) ([]ossfs.MultipartUploadInfo, error) {
	return a.svc.ListMultipartUploads(a.ctx, profile, prefix)
}

// AbortMultipartUpload는 지정한 미완료 멀티파트 업로드 세션을 중단한다.
func (a *App) AbortMultipartUpload(profile, key, uploadID string) error {
	return a.svc.AbortMultipartUpload(a.ctx, profile, key, uploadID)
}

// CleanMultipartUploads는 지정 기준을 초과한 미완료 멀티파트 업로드 세션을 일괄 정리한다.
func (a *App) CleanMultipartUploads(profile, prefix string, olderThanSeconds int64) (app.MultipartCleanResult, error) {
	var olderThan time.Duration
	if olderThanSeconds > 0 {
		olderThan = time.Duration(olderThanSeconds) * time.Second
	}
	return a.svc.CleanMultipartUploads(a.ctx, profile, prefix, olderThan)
}

// StartMigration은 비동기 마이그레이션 작업을 시작한다.
func (a *App) StartMigration(req app.MigrateRequest) (app.JobInfo, error) {
	return a.svc.StartMigration(a.ctx, req)
}

// ListJobs는 최근 작업 목록을 반환한다.
func (a *App) ListJobs() []app.JobInfo {
	return a.svc.ListJobs()
}
