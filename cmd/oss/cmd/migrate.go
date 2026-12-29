package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/internal/migrate"
)

func newMigrateCmd(opts *Options) *cobra.Command {
	var (
		strategy    string
		dryRun      bool
		force       bool
		concurrency int
		partSize    int64
	)

	migrateCmd := &cobra.Command{
		Use:   "migrate <src-profile>:<prefix> <dst-profile>:<prefix>",
		Short: "Migrate objects between profiles using no-relay-first strategies",
		Long:  "Automatically selects ServerSideCopy, ManagedTransfer, or zero-disk StreamingWorker between two configured profiles.",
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

			mOpts := migrate.Options{
				StrategyName: strategy,
				PartSize:     partSize * 1024 * 1024,
				Concurrency:  concurrency,
				DryRun:       dryRun,
				Force:        force,
				Logger:       opts.Logger,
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

	migrateCmd.Flags().StringVar(&strategy, "strategy", "auto", "Migration strategy (auto, server-side, managed, stream)")
	migrateCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print migration plan without transferring data")
	migrateCmd.Flags().BoolVar(&force, "force", false, "Skip checksum comparison and migrate all objects")
	migrateCmd.Flags().IntVar(&concurrency, "concurrency", 4, "Parallel worker count")
	migrateCmd.Flags().Int64Var(&partSize, "part-size", 8, "Multipart chunk size (MiB)")
	return migrateCmd
}

func splitProfileRef(arg string) (string, string, error) {
	idx := strings.Index(arg, ":")
	if idx <= 0 {
		return "", "", fmt.Errorf("invalid profile reference %q (expected <profile>:<prefix>)", arg)
	}
	return strings.TrimSpace(arg[:idx]), arg[idx+1:], nil
}
