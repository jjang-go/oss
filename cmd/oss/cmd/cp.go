package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func newCpCmd(opts *Options) *cobra.Command {
	var (
		force    bool
		dryRun   bool
		resume   bool
		delta    bool
		chunking string
		strategy string
		partSize int64
	)

	cpCmd := &cobra.Command{
		Use:   "cp <src> <dst>",
		Short: "Copy a file between local and remote (remote:<key> or oss://<key>)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcKey, srcRemote := parseRemoteRef(args[0])
			dstKey, dstRemote := parseRemoteRef(args[1])

			if srcRemote == dstRemote {
				if srcRemote {
					return copyServerSide(cmd, opts, srcKey, dstKey, dryRun)
				}
				return fmt.Errorf("cp requires a local/remote pair (use remote:<key> or oss://<key>)")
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

			syncOpts := ossfs.SyncOptions{
				Strategy: strat,
				PartSize: partSize * 1024 * 1024,
				DryRun:   dryRun,
				Force:    force,
				Resume:   resume,
				Delta:    delta,
				Chunking: chunkMode,
			}
			if syncOpts.PartSize <= 0 && prof.PartSizeMB > 0 {
				syncOpts.PartSize = prof.PartSizeMB * 1024 * 1024
			}

			syncer := ossfs.NewSyncer(store)
			var ev ossfs.SyncEvent
			if !srcRemote && dstRemote {
				ev, err = syncer.UploadFile(cmd.Context(), args[0], dstKey, syncOpts)
			} else {
				ev, err = syncer.DownloadFile(cmd.Context(), srcKey, args[1], syncOpts)
			}
			if err != nil {
				return err
			}

			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), ev)
			}
			reason := loc.Reason(ev.Reason)
			if ev.DryRun {
				reason += loc.T("cli.cp.dry_run_suffix")
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "[%s] %s (%s) - %s\n", ev.Action, ev.Key, formatBytes(ev.Size), reason)
			return err
		},
	}

	cpCmd.Flags().BoolVar(&force, "force", false, "Skip checksum comparison and force transfer")
	cpCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show planned operation without modifying data")
	cpCmd.Flags().BoolVar(&resume, "resume", false, "Resume interrupted downloads (.oss.part) and multipart uploads")
	cpCmd.Flags().BoolVar(&delta, "delta", false, "Upload only changed blocks/parts using server-side reassembly when supported")
	cpCmd.Flags().StringVar(&chunking, "chunking", string(ossfs.ChunkingFixed), "Delta chunking mode (fixed, cdc; cdc auto-enables --delta)")
	cpCmd.Flags().StringVar(&strategy, "strategy", "auto", "Comparison strategy (auto, etag, size-mtime)")
	cpCmd.Flags().Int64Var(&partSize, "part-size", 8, "Multipart chunk size (MiB)")
	return cpCmd
}

func copyServerSide(cmd *cobra.Command, opts *Options, srcKey, dstKey string, dryRun bool) error {
	store, _, _, loc, err := opts.openStore(cmd.Context())
	if err != nil {
		return err
	}
	defer store.Close()

	copier, ok := ossfs.AsServerSideCopier(store)
	if !ok {
		return fmt.Errorf("%w: ServerSideCopier", ossfs.ErrNotSupported)
	}
	if dryRun {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "[copy] %s -> %s%s\n", srcKey, dstKey, loc.T("cli.cp.dry_run_suffix"))
		return err
	}
	info, err := copier.Copy(cmd.Context(), srcKey, dstKey, ossfs.CopyOptions{})
	if err != nil {
		return err
	}
	if opts.JSONOutput {
		return writeJSON(cmd.OutOrStdout(), info)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "[copy] %s -> %s (ETag=%s)\n", srcKey, info.Key, info.ETag)
	return err
}
