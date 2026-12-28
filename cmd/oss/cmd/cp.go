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
		strategy string
		partSize int64
	)

	cpCmd := &cobra.Command{
		Use:   "cp <원본> <대상>",
		Short: "로컬과 원격(remote:<key> 또는 oss://<key>) 간 단일 파일 복사",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcKey, srcRemote := parseRemoteRef(args[0])
			dstKey, dstRemote := parseRemoteRef(args[1])

			if srcRemote == dstRemote {
				if srcRemote {
					return copyServerSide(cmd, opts, srcKey, dstKey, dryRun)
				}
				return fmt.Errorf("로컬과 원격 간 복사를 지원합니다. 원격 경로는 remote:<키> 또는 oss://<키>로 지정하세요")
			}

			strat, err := ossfs.ParseCompareStrategy(strategy)
			if err != nil {
				return err
			}

			store, prof, err := opts.openStore(cmd.Context())
			if err != nil {
				return err
			}
			defer store.Close()

			syncOpts := ossfs.SyncOptions{
				Strategy: strat,
				PartSize: partSize * 1024 * 1024,
				DryRun:   dryRun,
				Force:    force,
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
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "[%s] %s (%s) - %s\n", ev.Action, ev.Key, formatBytes(ev.Size), ev.Reason)
			return err
		},
	}

	cpCmd.Flags().BoolVar(&force, "force", false, "체크섬 비교를 건너뛰고 강제로 전송")
	cpCmd.Flags().BoolVar(&dryRun, "dry-run", false, "실제 전송 없이 예정된 작업만 표시")
	cpCmd.Flags().StringVar(&strategy, "strategy", "auto", "비교 전략 (auto, etag, size-mtime)")
	cpCmd.Flags().Int64Var(&partSize, "part-size", 8, "멀티파트 분할 크기 (MiB)")
	return cpCmd
}

func copyServerSide(cmd *cobra.Command, opts *Options, srcKey, dstKey string, dryRun bool) error {
	store, _, err := opts.openStore(cmd.Context())
	if err != nil {
		return err
	}
	defer store.Close()

	copier, ok := ossfs.AsServerSideCopier(store)
	if !ok {
		return fmt.Errorf("%w: 서버사이드 복사(ServerSideCopier)", ossfs.ErrNotSupported)
	}
	if dryRun {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "[copy] %s -> %s (dry-run)\n", srcKey, dstKey)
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
