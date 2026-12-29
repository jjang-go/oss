// Package cmd는 Cobra + Viper 기반 oss CLI 서브커맨드를 제공한다.
package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"go.uber.org/zap"

	"github.com/jjang-go/oss/internal/config"
	"github.com/jjang-go/oss/internal/i18n"
	"github.com/jjang-go/oss/internal/logging"
	"github.com/jjang-go/oss/internal/secret"
	"github.com/jjang-go/oss/pkg/ossfs"
)

// StoreOpener는 테스트에서 인메모리 Store를 주입하거나 기본 ossfs.Open을 대체하는 함수 시그니처다.
type StoreOpener func(ctx context.Context, prof config.ProfileConfig) (ossfs.Store, error)

// Options는 CLI 전역 플래그와 의존성 주입 설정을 보관한다.
type Options struct {
	ConfigPath   string
	ProfileName  string
	Lang         string
	Verbose      bool
	JSONOutput   bool
	Logger       *zap.Logger
	SecretStore  secret.Store
	ConfigLoader func(path string) (*config.AppConfig, error)
	StoreOpener  StoreOpener
}

// NewRootCmd는 모든 서브커맨드가 연결된 루트 cobra.Command를 생성한다.
func NewRootCmd(opts *Options) *cobra.Command {
	if opts == nil {
		opts = &Options{}
	}
	if opts.SecretStore == nil {
		opts.SecretStore = secret.OSKeyring{}
	}
	if opts.ConfigLoader == nil {
		opts.ConfigLoader = config.Load
	}
	if opts.StoreOpener == nil {
		opts.StoreOpener = defaultStoreOpener(opts)
	}

	root := &cobra.Command{
		Use:           "oss",
		Short:         "Unified Object Storage management CLI",
		Long:          "Manage AWS S3 and S3-compatible object storage over the shared pkg/ossfs package.",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			if opts.Logger == nil {
				zl, err := logging.New(opts.Verbose)
				if err != nil {
					return err
				}
				opts.Logger = zl
			}
			return nil
		},
		PersistentPostRun: func(_ *cobra.Command, _ []string) {
			if opts.Logger != nil {
				_ = opts.Logger.Sync()
			}
		},
	}

	pf := root.PersistentFlags()
	pf.StringVar(&opts.ConfigPath, "config", "", "YAML config file path (default: ./oss.yaml or ~/.config/oss/config.yaml)")
	pf.StringVar(&opts.ProfileName, "profile", "", "Profile name to use")
	pf.StringVar(&opts.Lang, "lang", "", "Display language (e.g. en, ko; default: en)")
	pf.BoolVarP(&opts.Verbose, "verbose", "v", false, "Enable debug logging")
	pf.BoolVar(&opts.JSONOutput, "json", false, "Output results as JSON")

	root.AddCommand(
		newAuthCmd(opts),
		newProfileCmd(opts),
		newLsCmd(opts),
		newStatCmd(opts),
		newMetaCmd(opts),
		newCpCmd(opts),
		newRmCmd(opts),
		newSyncCmd(opts),
		newMultipartCmd(opts),
		newMigrateCmd(opts),
		newTUICmd(opts),
	)
	return root
}

func (o *Options) localizer(cfg *config.AppConfig) *i18n.Localizer {
	cfgLang := ""
	if cfg != nil {
		cfgLang = cfg.Language
	}
	lang := i18n.ResolveLanguage(o.Lang, os.Getenv("OSS_LANG"), cfgLang)
	// 명시 플래그/환경변수/설정과 OS 로케일이 모두 비어 있으면 영어를 기본값으로 사용한다.
	if o.Lang == "" && os.Getenv("OSS_LANG") == "" && cfgLang == "" {
		return i18n.New("en")
	}
	return i18n.New(lang)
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
		if opts.Verbose && opts.Logger != nil {
			mws = append([]ossfs.Middleware{ossfs.WithLogging(logging.NewOSSFSAdapter(opts.Logger))}, mws...)
		}
		return ossfs.Chain(base, mws...), nil
	}
}

func (o *Options) loadConfigAndLocalizer() (*config.AppConfig, *i18n.Localizer, error) {
	cfg, err := o.ConfigLoader(o.ConfigPath)
	if err != nil {
		return nil, i18n.New("en"), err
	}
	return cfg, o.localizer(cfg), nil
}

func (o *Options) openStore(ctx context.Context) (ossfs.Store, config.ProfileConfig, *config.AppConfig, *i18n.Localizer, error) {
	cfg, loc, err := o.loadConfigAndLocalizer()
	if err != nil {
		return nil, config.ProfileConfig{}, nil, loc, err
	}
	_, prof, err := cfg.ResolveProfile(o.ProfileName)
	if err != nil {
		return nil, config.ProfileConfig{}, cfg, loc, err
	}
	resolved, err := prof.ResolveSecrets(o.SecretStore)
	if err != nil {
		return nil, config.ProfileConfig{}, cfg, loc, err
	}
	store, err := o.StoreOpener(ctx, resolved)
	if err != nil {
		return nil, config.ProfileConfig{}, cfg, loc, err
	}
	return store, resolved, cfg, loc, nil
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
