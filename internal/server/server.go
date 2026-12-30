// Package server는 Echo v5 기반 REST API와 SSE 실시간 진행률 스트림을 제공한다.
package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/jjang-go/oss/internal/app"
	"github.com/jjang-go/oss/internal/i18n"
	"github.com/jjang-go/oss/pkg/ossfs"
)

// Config는 Echo v5 HTTP 서버의 보안·CORS·정적 파일 옵션이다.
type Config struct {
	// Token이 비어 있지 않으면 /api/health를 제외한 모든 /api/* 요청에 Bearer 또는 ?token= 검증을 강제한다.
	Token        string
	AllowOrigins []string
	StaticFS     fs.FS
	Logger       *zap.Logger
}

// New는 모든 REST API, SSE 스트림, 선택적 정적 SPA 핸들러가 연결된 *echo.Echo 인스턴스를 생성한다.
func New(svc *app.Service, cfg Config) *echo.Echo {
	e := echo.New()

	origins := cfg.AllowOrigins
	if len(origins) == 0 {
		origins = []string{"http://localhost:5173", "http://127.0.0.1:5173"}
	}
	e.Use(corsMiddleware(origins))

	api := e.Group("/api")
	api.GET("/health", func(c *echo.Context) error {
		return c.JSON(http.StatusOK, map[string]any{
			"status":    "ok",
			"languages": i18n.SupportedLanguages(),
		})
	})

	protected := api.Group("")
	if cfg.Token != "" {
		protected.Use(tokenAuthMiddleware(cfg.Token))
	}

	protected.GET("/profiles", func(c *echo.Context) error {
		profiles, err := svc.ListProfiles()
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, profiles)
	})

	protected.GET("/profiles/:profile/objects", func(c *echo.Context) error {
		profile := c.Param("profile")
		prefix := c.QueryParam("prefix")
		recursive := c.QueryParam("recursive") == "true" || c.QueryParam("recursive") == "1"
		limit, _ := strconv.Atoi(c.QueryParam("limit"))

		page, err := svc.ListObjects(c.Request().Context(), profile, prefix, recursive, limit)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, page)
	})

	protected.GET("/profiles/:profile/stat", func(c *echo.Context) error {
		profile := c.Param("profile")
		key := c.QueryParam("key")
		info, err := svc.StatObject(c.Request().Context(), profile, key)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, info)
	})

	protected.GET("/profiles/:profile/download", func(c *echo.Context) error {
		profile := c.Param("profile")
		key := c.QueryParam("key")
		rc, info, err := svc.GetObject(c.Request().Context(), profile, key)
		if err != nil {
			return writeError(c, err)
		}
		defer rc.Close()

		ct := info.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		res := c.Response()
		res.Header().Set("Content-Type", ct)
		disposition := "attachment"
		if inline := c.QueryParam("inline"); inline == "1" || inline == "true" {
			disposition = "inline"
		}
		res.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"`, disposition, path.Base(info.Key)))
		if info.Size > 0 {
			res.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
		}
		if info.ETag != "" {
			res.Header().Set("ETag", fmt.Sprintf(`"%s"`, info.ETag))
		}
		res.WriteHeader(http.StatusOK)
		// 대용량 객체를 메모리에 적재하지 않고 바로 스트리밍한다.
		_, _ = io.Copy(res, rc)
		return nil
	})

	protected.POST("/profiles/:profile/upload", func(c *echo.Context) error {
		profile := c.Param("profile")
		fh, err := c.FormFile("file")
		if err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "multipart field 'file' is required"})
		}
		key := strings.TrimSpace(c.FormValue("key"))
		if key == "" {
			key = fh.Filename
		}
		src, err := fh.Open()
		if err != nil {
			return writeError(c, err)
		}
		defer src.Close()

		info, err := svc.PutObject(c.Request().Context(), profile, key, src, ossfs.PutOptions{
			ContentType:   fh.Header.Get("Content-Type"),
			ContentLength: fh.Size,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusCreated, info)
	})

	protected.DELETE("/profiles/:profile/objects", func(c *echo.Context) error {
		profile := c.Param("profile")
		key := c.QueryParam("key")
		if err := svc.DeleteObject(c.Request().Context(), profile, key); err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, map[string]any{"deleted": true, "key": key})
	})

	protected.POST("/profiles/:profile/objects/batch-delete", func(c *echo.Context) error {
		profile := c.Param("profile")
		var body struct {
			Keys []string `json:"keys"`
		}
		if err := c.Bind(&body); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}
		res, err := svc.DeleteObjects(c.Request().Context(), profile, body.Keys)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, res)
	})

	protected.POST("/profiles/:profile/copy", func(c *echo.Context) error {
		profile := c.Param("profile")
		var body struct {
			SrcKey string `json:"srcKey"`
			DstKey string `json:"dstKey"`
		}
		if err := c.Bind(&body); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}
		info, err := svc.CopyObject(c.Request().Context(), profile, body.SrcKey, body.DstKey)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, info)
	})

	protected.PATCH("/profiles/:profile/metadata", func(c *echo.Context) error {
		profile := c.Param("profile")
		var body struct {
			Key             string               `json:"key"`
			System          ossfs.SystemMetadata `json:"system"`
			ReplaceSystem   bool                 `json:"replaceSystem"`
			Metadata        map[string]string    `json:"metadata"`
			ReplaceMetadata bool                 `json:"replaceMetadata"`
			DeleteKeys      []string             `json:"deleteKeys"`
			RemoveKeys      []string             `json:"removeKeys"`
		}
		if err := c.Bind(&body); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}
		if strings.TrimSpace(body.Key) == "" {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "key is required"})
		}
		delKeys := append([]string(nil), body.DeleteKeys...)
		delKeys = append(delKeys, body.RemoveKeys...)
		info, err := svc.UpdateObjectMetadata(c.Request().Context(), profile, body.Key, ossfs.MetadataUpdateOptions{
			System:          body.System,
			ReplaceSystem:   body.ReplaceSystem,
			Metadata:        body.Metadata,
			ReplaceMetadata: body.ReplaceMetadata,
			DeleteKeys:      delKeys,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, info)
	})

	protected.GET("/profiles/:profile/multiparts", func(c *echo.Context) error {
		profile := c.Param("profile")
		prefix := c.QueryParam("prefix")
		uploads, err := svc.ListMultipartUploads(c.Request().Context(), profile, prefix)
		if err != nil {
			return writeError(c, err)
		}
		if uploads == nil {
			uploads = []ossfs.MultipartUploadInfo{}
		}
		return c.JSON(http.StatusOK, uploads)
	})

	protected.DELETE("/profiles/:profile/multiparts", func(c *echo.Context) error {
		profile := c.Param("profile")
		key := c.QueryParam("key")
		uploadID := c.QueryParam("uploadId")
		if key == "" || uploadID == "" {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "key and uploadId are required"})
		}
		if err := svc.AbortMultipartUpload(c.Request().Context(), profile, key, uploadID); err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, map[string]any{"aborted": true, "key": key, "uploadId": uploadID})
	})

	protected.POST("/profiles/:profile/multiparts/clean", func(c *echo.Context) error {
		profile := c.Param("profile")
		var body struct {
			Prefix           string `json:"prefix"`
			OlderThanSeconds int64  `json:"olderThanSeconds"`
		}
		if err := c.Bind(&body); err != nil && !errors.Is(err, io.EOF) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}
		var olderThan time.Duration
		if body.OlderThanSeconds > 0 {
			olderThan = time.Duration(body.OlderThanSeconds) * time.Second
		}
		res, err := svc.CleanMultipartUploads(c.Request().Context(), profile, body.Prefix, olderThan)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusOK, res)
	})

	protected.POST("/migrations", func(c *echo.Context) error {
		var req app.MigrateRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}
		job, err := svc.StartMigration(c.Request().Context(), req)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(http.StatusAccepted, job)
	})

	protected.GET("/jobs", func(c *echo.Context) error {
		return c.JSON(http.StatusOK, svc.ListJobs())
	})

	protected.GET("/events", func(c *echo.Context) error {
		res := c.Response()
		flusher, ok := res.(http.Flusher)
		if !ok {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		}

		res.Header().Set("Content-Type", "text/event-stream")
		res.Header().Set("Cache-Control", "no-cache")
		res.Header().Set("Connection", "keep-alive")
		res.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(res, ": connected\n\n")
		flusher.Flush()

		ch, cancel := svc.SubscribeEvents()
		defer cancel()

		ctx := c.Request().Context()
		for {
			select {
			case <-ctx.Done():
				return nil
			case ev, open := <-ch:
				if !open {
					return nil
				}
				payload, err := json.Marshal(ev)
				if err != nil {
					continue
				}
				_, _ = fmt.Fprintf(res, "data: %s\n\n", payload)
				flusher.Flush()
			}
		}
	})

	if cfg.StaticFS != nil {
		e.GET("/*", spaHandler(cfg.StaticFS))
	}

	return e
}

func corsMiddleware(allowed []string) echo.MiddlewareFunc {
	allowSet := make(map[string]struct{}, len(allowed))
	for _, o := range allowed {
		allowSet[strings.TrimRight(o, "/")] = struct{}{}
	}
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			origin := strings.TrimRight(c.Request().Header.Get("Origin"), "/")
			if _, ok := allowSet[origin]; ok {
				h := c.Response().Header()
				h.Set("Access-Control-Allow-Origin", origin)
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			}
			if c.Request().Method == http.MethodOptions {
				return c.NoContent(http.StatusNoContent)
			}
			return next(c)
		}
	}
}

func tokenAuthMiddleware(expected string) echo.MiddlewareFunc {
	expectedBytes := []byte(expected)
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			tok := ""
			auth := c.Request().Header.Get("Authorization")
			if strings.HasPrefix(auth, "Bearer ") {
				tok = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
			}
			if tok == "" {
				// 브라우저 EventSource(SSE) 및 다운로드 링크는 헤더 대신 ?token= 쿼리를 사용할 수 있다.
				tok = c.QueryParam("token")
			}
			if len(tok) != len(expectedBytes) || subtle.ConstantTimeCompare([]byte(tok), expectedBytes) != 1 {
				return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			}
			return next(c)
		}
	}
}

func spaHandler(staticFS fs.FS) echo.HandlerFunc {
	fileServer := http.FileServer(http.FS(staticFS))
	return func(c *echo.Context) error {
		reqPath := strings.TrimPrefix(path.Clean(c.Request().URL.Path), "/")
		if reqPath == "" {
			reqPath = "index.html"
		}
		if _, err := fs.Stat(staticFS, reqPath); err == nil {
			fileServer.ServeHTTP(c.Response(), c.Request())
			return nil
		}
		indexBytes, err := fs.ReadFile(staticFS, "index.html")
		if err != nil {
			return c.NoContent(http.StatusNotFound)
		}
		return c.HTMLBlob(http.StatusOK, indexBytes)
	}
}

func writeError(c *echo.Context, err error) error {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ossfs.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ossfs.ErrInvalidKey):
		status = http.StatusBadRequest
	case errors.Is(err, ossfs.ErrNotSupported):
		status = http.StatusNotImplemented
	case errors.Is(err, ossfs.ErrChecksumMismatch):
		status = http.StatusUnprocessableEntity
	}
	return c.JSON(status, map[string]string{"error": err.Error()})
}
