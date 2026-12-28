// Package cmd는 Cobra + Viper 기반 oss CLI 서브커맨드를 제공한다.
package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/pkg/ossfs"
)

// StoreOpener는 테스트에서 인메모리 Store를 주입하거나 기본 ossfs.Open을 대체하는 함수 시그니처다.
type StoreOpener func(ctx context.Context, prof config.ProfileConfig) (ossfs.Store, error)

// Options는 CLI 전역 플래그와 의존성 주입 설정을 보관한다.
type Options struct {
	ConfigPath   string
	ProfileName  string
	Verbose      bool
	JSONOutput   bool
	ConfigLoader func(path string) (*config.AppConfig, error)
	StoreOpener  StoreOpener
}

// NewRootCmd는 모든 서브커맨드가 연결된 루트 cobra.Command를 생성한다.
func NewRootCmd(opts *Options) *cobra.Command {
	if opts == nil {
		opts = &Options{}
	}
	if opts.ConfigLoader == nil {
		opts.ConfigLoader = config.Load
	}
	if opts.StoreOpener == nil {
		opts.StoreOpener = defaultStoreOpener(opts)
	}

	root := &cobra.Command{
		Use:           "oss",
		Short:         "통합 Object Storage 관리 CLI",
		Long:          "AWS S3 및 S3 호환 스토리지를 단일 공용 패키지(pkg/ossfs) 위에서 조회·전송·증분 동기화하는 CLI다.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	pf := root.PersistentFlags()
	pf.StringVar(&opts.ConfigPath, "config", "", "YAML 설정 파일 경로 (기본: ./oss.yaml 또는 ~/.config/oss/config.yaml)")
	pf.StringVar(&opts.ProfileName, "profile", "", "사용할 프로파일 이름")
	pf.BoolVarP(&opts.Verbose, "verbose", "v", false, "디버그 로그 출력")
	pf.BoolVar(&opts.JSONOutput, "json", false, "결과를 JSON 형식으로 출력")

	root.AddCommand(
		newProfileCmd(opts),
		newLsCmd(opts),
		newStatCmd(opts),
		newCpCmd(opts),
		newRmCmd(opts),
		newSyncCmd(opts),
	)
	return root
}

func defaultStoreOpener(opts *Options) StoreOpener {
	return func(ctx context.Context, prof config.ProfileConfig) (ossfs.Store, error) {
		base, err := ossfs.Open(ctx, prof.ToDriverConfig())
		if err != nil {
			return nil, err
		}
		mws := []ossfs.Middleware{
			ossfs.WithRetry(ossfs.RetryConfig{}),
		}
		if opts.Verbose {
			logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
			mws = append([]ossfs.Middleware{ossfs.WithLogging(logger)}, mws...)
		}
		return ossfs.Chain(base, mws...), nil
	}
}

func (o *Options) openStore(ctx context.Context) (ossfs.Store, config.ProfileConfig, error) {
	cfg, err := o.ConfigLoader(o.ConfigPath)
	if err != nil {
		return nil, config.ProfileConfig{}, err
	}
	_, prof, err := cfg.ResolveProfile(o.ProfileName)
	if err != nil {
		return nil, config.ProfileConfig{}, err
	}
	store, err := o.StoreOpener(ctx, prof)
	if err != nil {
		return nil, config.ProfileConfig{}, err
	}
	return store, prof, nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// parseRemoteRef는 "remote:<key>" 또는 "oss://<key>" 형식이면 원격 키와 true를 반환한다.
func parseRemoteRef(arg string) (string, bool) {
	if strings.HasPrefix(arg, "remote:") {
		return strings.TrimPrefix(arg, "remote:"), true
	}
	if strings.HasPrefix(arg, "oss://") {
		return strings.TrimPrefix(arg, "oss://"), true
	}
	return "", false
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
