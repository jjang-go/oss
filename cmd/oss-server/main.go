package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/jjang-go/oss/internal/app"
	"github.com/jjang-go/oss/internal/logging"
	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/internal/migrate/sts"
	"github.com/jjang-go/oss/internal/server"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/ibmcos"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/memory"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/oci"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

func main() {
	var (
		addr    = flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
		cfgPath = flag.String("config", "", "YAML config file path")
		token   = flag.String("token", "", "API bearer token (auto-generated if empty)")
		noAuth  = flag.Bool("no-auth", false, "Disable API token authentication (unsafe on public interfaces)")
		webDir  = flag.String("web-dir", "", "Directory containing built React web assets (e.g. web/dist)")
		verbose = flag.Bool("verbose", false, "Enable debug logging")
	)
	flag.Parse()

	zl, err := logging.New(*verbose)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = zl.Sync() }()

	apiToken := *token
	if !*noAuth && apiToken == "" {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			zl.Fatal("failed to generate api token", zap.Error(err))
		}
		apiToken = hex.EncodeToString(buf)
		fmt.Fprintf(os.Stderr, "oss-server listening on http://%s\n", *addr)
		fmt.Fprintf(os.Stderr, "API token (use Authorization: Bearer <token>): %s\n", apiToken)
	} else {
		fmt.Fprintf(os.Stderr, "oss-server listening on http://%s\n", *addr)
	}

	var staticFS fs.FS
	if *webDir != "" {
		staticFS = os.DirFS(*webDir)
	}

	migrate.RegisterManagedBatchProvider(sts.NewProvider(sts.Config{}))
	svc := app.NewService(app.ServiceOptions{
		ConfigPath: *cfgPath,
		Logger:     zl,
	})
	e := server.New(svc, server.Config{
		Token:    apiToken,
		StaticFS: staticFS,
		Logger:   zl,
	})

	srv := &http.Server{
		Addr:    *addr,
		Handler: e,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		zl.Error("server stopped", zap.Error(err))
	}
}
