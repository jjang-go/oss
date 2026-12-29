package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/internal/migrate"
	"github.com/jjang-go/oss/pkg/ossfs"
)

func newMigrateCmd(opts *Options) *cobra.Command {
	var (
		strategy        string
		metadataMode    string
		dryRun          bool
		force           bool
		concurrency     int
		partConcurrency int
		partSize        int64
		includes        []string
		excludes        []string
		includePrefixes []string
		excludePrefixes []string
		includeSuffixes []string
		excludeSuffixes []string
		keys            []string
		keysFile        string
	)

	migrateCmd := &cobra.Command{
		Use:   "migrate <src-profile>:<prefix> <dst-profile>:<prefix>",
		Short: "Migrate objects between profiles using no-relay-first strategies",
		Long:  "Automatically selects ServerSideCopy, URLPull, ManagedTransfer (destination-pull first), or parallel Range multipart StreamingWorker between two configured profiles.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcName, srcPrefix, err := splitProfileRef(args[0])
			if err != nil {
				return err
			}
			dstName, dstPrefix, err := splitProfileRef(args[1])
			if err != nil {
				return err
			}

			cfg, loc, err := opts.loadConfigAndLocalizer()
			if err != nil {
				return err
			}
			sName, sProf, err := cfg.ResolveProfile(srcName)
			if err != nil {
				return err
			}
			sProf, err = sProf.ResolveSecrets(opts.SecretStore)
			if err != nil {
				return err
			}
			dName, dProf, err := cfg.ResolveProfile(dstName)
			if err != nil {
				return err
			}
			dProf, err = dProf.ResolveSecrets(opts.SecretStore)
			if err != nil {
				return err
			}

			srcStore, err := opts.StoreOpener(cmd.Context(), sProf)
			if err != nil {
				return err
			}
			defer srcStore.Close()

			dstStore, err := opts.StoreOpener(cmd.Context(), dProf)
			if err != nil {
				return err
			}
			defer dstStore.Close()

			srcEP := migrate.Endpoint{
				Name:        sName,
				Driver:      sProf.Driver,
				Bucket:      sProf.Bucket,
				Region:      sProf.Region,
				EndpointURL: sProf.Endpoint,
				Store:       srcStore,
			}
			dstEP := migrate.Endpoint{
				Name:        dName,
				Driver:      dProf.Driver,
				Bucket:      dProf.Bucket,
				Region:      dProf.Region,
				EndpointURL: dProf.Endpoint,
				Store:       dstStore,
			}

			allKeys := append([]string(nil), keys...)
			if keysFile != "" {
				fileKeys, fErr := migrate.LoadKeysFile(keysFile)
				if fErr != nil {
					return fErr
				}
				allKeys = append(allKeys, fileKeys...)
			}

			metaMode, err := ossfs.ParseMetadataMode(metadataMode)
			if err != nil {
				return err
			}

			mOpts := migrate.Options{
				StrategyName:    strategy,
				MetadataMode:    metaMode,
				PartSize:        partSize * 1024 * 1024,
				Concurrency:     concurrency,
				PartConcurrency: partConcurrency,
				Filter: migrate.FilterOptions{
					Include:         includes,
					Exclude:         excludes,
					IncludePrefixes: includePrefixes,
					ExcludePrefixes: excludePrefixes,
					IncludeSuffixes: includeSuffixes,
					ExcludeSuffixes: excludeSuffixes,
					Keys:            allKeys,
				},
				DryRun: dryRun,
				Force:  force,
				Logger: opts.Logger,
			}

			eng := migrate.NewEngine()
			rep, err := eng.Run(cmd.Context(), srcEP, dstEP, srcPrefix, dstPrefix, mOpts)

			if opts.JSONOutput {
				_ = writeJSON(cmd.OutOrStdout(), rep)
				return err
			}

			relayText := loc.T("cli.migrate.relay_no")
			if rep.RelaysThroughLocal {
				relayText = loc.T("cli.migrate.relay_yes")
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintln(out, loc.T("cli.migrate.summary_header", map[string]any{
				"Strategy": rep.Strategy,
				"Relay":    relayText,
			}))
			_, _ = fmt.Fprintln(out, loc.TPlural("cli.migrate.migrated", rep.Migrated, nil))
			_, _ = fmt.Fprintln(out, loc.TPlural("cli.migrate.skipped", rep.Skipped, map[string]any{"Saved": formatBytes(rep.BytesSaved)}))
			_, _ = fmt.Fprintln(out, loc.T("cli.sync.transferred", map[string]any{"Bytes": formatBytes(rep.BytesTransferred)}))
			if rep.Failed > 0 {
				_, _ = fmt.Fprintln(out, loc.TPlural("cli.sync.failed", rep.Failed, nil))
			}
			return err
		},
	}

	migrateCmd.Flags().StringVar(&strategy, "strategy", "auto", "Migration strategy (auto, server-side, url-pull, managed, stream)")
	migrateCmd.Flags().StringVar(&metadataMode, "metadata-mode", string(ossfs.MetadataModeBestEffort), "Cross-CSP metadata handling mode (best-effort, strict, skip)")
	migrateCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print migration plan without transferring data")
	migrateCmd.Flags().BoolVar(&force, "force", false, "Skip checksum comparison and migrate all objects")
	migrateCmd.Flags().IntVar(&concurrency, "concurrency", 4, "Parallel object worker count")
	migrateCmd.Flags().IntVar(&partConcurrency, "part-concurrency", 4, "Parallel Range multipart worker count per large object")
	migrateCmd.Flags().Int64Var(&partSize, "part-size", 8, "Multipart chunk size (MiB)")
	migrateCmd.Flags().StringArrayVar(&includes, "include", nil, "Glob pattern to include (repeatable)")
	migrateCmd.Flags().StringArrayVar(&excludes, "exclude", nil, "Glob pattern to exclude (repeatable, takes precedence)")
	migrateCmd.Flags().StringArrayVar(&includePrefixes, "include-prefix", nil, "Literal prefix to include (repeatable, server-side List optimization)")
	migrateCmd.Flags().StringArrayVar(&excludePrefixes, "exclude-prefix", nil, "Literal prefix to exclude (repeatable, takes precedence)")
	migrateCmd.Flags().StringArrayVar(&includeSuffixes, "include-suffix", nil, "Literal suffix to include (repeatable)")
	migrateCmd.Flags().StringArrayVar(&excludeSuffixes, "exclude-suffix", nil, "Literal suffix to exclude (repeatable, takes precedence)")
	migrateCmd.Flags().StringArrayVar(&keys, "key", nil, "Explicit object key to migrate (repeatable)")
	migrateCmd.Flags().StringVar(&keysFile, "keys-file", "", "Path to a newline-delimited list of object keys")
	return migrateCmd
}

func splitProfileRef(arg string) (string, string, error) {
	idx := strings.Index(arg, ":")
	if idx <= 0 {
		return "", "", fmt.Errorf("invalid profile reference %q (expected <profile>:<prefix>)", arg)
	}
	return strings.TrimSpace(arg[:idx]), arg[idx+1:], nil
}
