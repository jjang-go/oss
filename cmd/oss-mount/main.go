package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/internal/logging"
	"github.com/jjang-go/oss/internal/mount"
	"github.com/jjang-go/oss/internal/secret"
	"github.com/jjang-go/oss/pkg/ossfs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/azblob"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/gcs"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/ibmcos"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/memory"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/oci"
	_ "github.com/jjang-go/oss/pkg/ossfs/driver/s3"
)

func main() {
	var (
		cfgPath           = flag.String("config", "", "YAML config file path")
		profile           = flag.String("profile", "", "Profile name to mount")
		prefix            = flag.String("prefix", "", "Remote prefix to mount")
		addr              = flag.String("addr", "127.0.0.1:9090", "Local WebDAV listen address")
		cacheDir          = flag.String("cache-dir", "", "Local cache directory (temp dir if empty)")
		cacheMode         = flag.String("cache-mode", "writes", "Cache mode (writes, read-only, full)")
		attrTTL           = flag.Duration("attr-ttl", 30*time.Second, "Metadata cache TTL")
		readOnly          = flag.Bool("read-only", false, "Shorthand for --cache-mode=read-only")
		overwriteConflict = flag.Bool("overwrite-conflict", false, "Allow overwriting remotely modified objects")
		verbose           = flag.Bool("verbose", false, "Enable debug logging")
	)
	flag.Parse()

	zl, err := logging.New(*verbose)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = zl.Sync() }()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	name, prof, err := cfg.ResolveProfile(*profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	resolved, err := prof.ResolveSecrets(secret.OSKeyring{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	ctx := context.Background()
	base, err := ossfs.Open(ctx, resolved.ToDriverConfig())
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	store := ossfs.Chain(
		base,
		ossfs.WithLogging(logging.NewOSSFSAdapter(zl)),
		ossfs.WithRetry(ossfs.RetryConfig{}),
	)
	defer store.Close()

	mode := *cacheMode
	if *readOnly {
		mode = "read-only"
	}
	vfs, err := mount.NewVFS(store, mount.Options{
		Prefix:              *prefix,
		CacheDir:            *cacheDir,
		CacheMode:           mode,
		AttrTTL:             *attrTTL,
		OverwriteOnConflict: *overwriteConflict,
		Logger:              zl,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:    *addr,
		Handler: mount.NewWebDAVHandler(vfs),
	}

	fmt.Fprintf(os.Stderr, "oss-mount serving profile %q on http://%s/ (mode: %s)\n", name, *addr, mode)
	fmt.Fprintln(os.Stderr, mount.MountHint(*addr))

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-sigCtx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		if closeErr := vfs.Close(shutdownCtx); closeErr != nil {
			zl.Error("unmount flush failed", zap.Error(closeErr))
		}
	}()

	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		zl.Error("mount server stopped", zap.Error(err))
		os.Exit(1)
	}
}
