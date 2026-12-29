package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func newSyncCmd(opts *Options) *cobra.Command {
	var (
		dryRun          bool
		deleteExtra     bool
		force           bool
		resume          bool
		delta           bool
		chunking        string
		strategy        string
		concurrency     int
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

	syncCmd := &cobra.Command{
		Use:   "sync <src> <dst>",
		Short: "Incremental directory sync using checksums and ETags",
		Long:  "Transfer only changed files between a local directory and remote prefix (remote:<prefix> or oss://<prefix>).",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcPrefix, srcRemote := parseRemoteRef(args[0])
			dstPrefix, dstRemote := parseRemoteRef(args[1])

			if srcRemote == dstRemote {
				return fmt.Errorf("sync requires a local directory and remote prefix pair (remote:<prefix> or oss://<prefix>)")
			}

			strat, err := ossfs.ParseCompareStrategy(strategy)
			if err != nil {
				return err
			}
			chunkMode, err := ossfs.ParseChunkingMode(chunking)
			if err != nil {
				return err
			}
			if chunkMode == ossfs.ChunkingCDC {
				delta = true
			}

			store, prof, _, loc, err := opts.openStore(cmd.Context())
			if err != nil {
				return err
			}
			defer store.Close()

			if concurrency <= 0 {
				if prof.Concurrency > 0 {
					concurrency = prof.Concurrency
				} else {
					concurrency = 4
				}
			}
			psBytes := partSize * 1024 * 1024
			if psBytes <= 0 && prof.PartSizeMB > 0 {
				psBytes = prof.PartSizeMB * 1024 * 1024
			}

			allKeys := append([]string(nil), keys...)
			if keysFile != "" {
				fileKeys, fErr := ossfs.LoadKeysFile(keysFile)
				if fErr != nil {
					return fErr
				}
				allKeys = append(allKeys, fileKeys...)
			}

			syncOpts := ossfs.SyncOptions{
				Strategy:    strat,
				PartSize:    psBytes,
				Concurrency: concurrency,
				DryRun:      dryRun,
				DeleteExtra: deleteExtra,
				Force:       force,
				Resume:      resume,
				Delta:       delta,
				Chunking:    chunkMode,
				Filter: ossfs.Filter{
					Include:         includes,
					Exclude:         excludes,
					IncludePrefixes: includePrefixes,
					ExcludePrefixes: excludePrefixes,
					IncludeSuffixes: includeSuffixes,
					ExcludeSuffixes: excludeSuffixes,
					Keys:            allKeys,
				},
			}

			syncer := ossfs.NewSyncer(store)
			var report ossfs.SyncReport
			if !srcRemote && dstRemote {
				report, err = syncer.UploadDir(cmd.Context(), args[0], dstPrefix, syncOpts)
			} else {
				report, err = syncer.DownloadDir(cmd.Context(), srcPrefix, args[1], syncOpts)
			}

			if opts.JSONOutput {
				_ = writeJSON(cmd.OutOrStdout(), report)
				return err
			}

			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintln(out, loc.T("cli.sync.summary_header", map[string]any{"Strategy": strat.Name()}))
			_, _ = fmt.Fprintln(out, loc.TPlural("cli.sync.uploaded", report.Uploaded, nil))
			_, _ = fmt.Fprintln(out, loc.TPlural("cli.sync.downloaded", report.Downloaded, nil))
			_, _ = fmt.Fprintln(out, loc.TPlural("cli.sync.skipped", report.Skipped, map[string]any{"Saved": formatBytes(report.BytesSaved)}))
			_, _ = fmt.Fprintln(out, loc.TPlural("cli.sync.deleted", report.Deleted, nil))
			_, _ = fmt.Fprintln(out, loc.T("cli.sync.transferred", map[string]any{"Bytes": formatBytes(report.BytesTransferred)}))
			if report.BytesReused > 0 {
				_, _ = fmt.Fprintln(out, loc.T("cli.sync.reused", map[string]any{"Bytes": formatBytes(report.BytesReused)}))
			}
			if report.Failed > 0 {
				_, _ = fmt.Fprintln(out, loc.TPlural("cli.sync.failed", report.Failed, nil))
			}
			return err
		},
	}

	syncCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Plan changes without transferring or deleting")
	syncCmd.Flags().BoolVar(&deleteExtra, "delete", false, "Delete destination files/objects absent from source")
	syncCmd.Flags().BoolVar(&force, "force", false, "Skip comparison and force transfer of all files")
	syncCmd.Flags().BoolVar(&resume, "resume", false, "Resume interrupted downloads (.oss.part) and multipart uploads")
	syncCmd.Flags().BoolVar(&delta, "delta", false, "Upload only changed blocks/parts using server-side reassembly when supported")
	syncCmd.Flags().StringVar(&chunking, "chunking", string(ossfs.ChunkingFixed), "Delta chunking mode (fixed, cdc; cdc auto-enables --delta)")
	syncCmd.Flags().StringVar(&strategy, "strategy", "auto", "Comparison strategy (auto, etag, size-mtime)")
	syncCmd.Flags().IntVar(&concurrency, "concurrency", 0, "Parallel worker count (default: profile or 4)")
	syncCmd.Flags().Int64Var(&partSize, "part-size", 8, "Multipart chunk size (MiB)")
	syncCmd.Flags().StringArrayVar(&includes, "include", nil, "Glob pattern to include (repeatable)")
	syncCmd.Flags().StringArrayVar(&excludes, "exclude", nil, "Glob pattern to exclude (repeatable, takes precedence)")
	syncCmd.Flags().StringArrayVar(&includePrefixes, "include-prefix", nil, "Literal prefix to include (repeatable, server-side List optimization)")
	syncCmd.Flags().StringArrayVar(&excludePrefixes, "exclude-prefix", nil, "Literal prefix to exclude (repeatable, takes precedence)")
	syncCmd.Flags().StringArrayVar(&includeSuffixes, "include-suffix", nil, "Literal suffix to include (repeatable)")
	syncCmd.Flags().StringArrayVar(&excludeSuffixes, "exclude-suffix", nil, "Literal suffix to exclude (repeatable, takes precedence)")
	syncCmd.Flags().StringArrayVar(&keys, "key", nil, "Explicit object key / relative path to sync (repeatable)")
	syncCmd.Flags().StringVar(&keysFile, "keys-file", "", "Path to a newline-delimited list of object keys")
	return syncCmd
}
