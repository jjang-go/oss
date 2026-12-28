package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func newSyncCmd(opts *Options) *cobra.Command {
	var (
		dryRun      bool
		deleteExtra bool
		force       bool
		strategy    string
		concurrency int
		partSize    int64
	)

	syncCmd := &cobra.Command{
		Use:   "sync <원본> <대상>",
		Short: "체크섬/ETag 기반 최소 데이터 이동 디렉터리 동기화",
		Long:  "로컬 디렉터리와 원격 프리픽스(remote:<prefix> 또는 oss://<prefix>) 간 변경된 파일만 동기화한다.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcPrefix, srcRemote := parseRemoteRef(args[0])
			dstPrefix, dstRemote := parseRemoteRef(args[1])

			if srcRemote == dstRemote {
				return fmt.Errorf("로컬 디렉터리와 원격 프리픽스(remote:<prefix> 또는 oss://<prefix>) 쌍으로 지정하세요")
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

			syncOpts := ossfs.SyncOptions{
				Strategy:    strat,
				PartSize:    psBytes,
				Concurrency: concurrency,
				DryRun:      dryRun,
				DeleteExtra: deleteExtra,
				Force:       force,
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
			_, _ = fmt.Fprintf(out, "동기화 요약 (전략: %s)\n", strat.Name())
			_, _ = fmt.Fprintf(out, "  업로드: %d건\n", report.Uploaded)
			_, _ = fmt.Fprintf(out, "  다운로드: %d건\n", report.Downloaded)
			_, _ = fmt.Fprintf(out, "  건너뜀: %d건 (절감: %s)\n", report.Skipped, formatBytes(report.BytesSaved))
			_, _ = fmt.Fprintf(out, "  삭제: %d건\n", report.Deleted)
			_, _ = fmt.Fprintf(out, "  전송량: %s\n", formatBytes(report.BytesTransferred))
			if report.Failed > 0 {
				_, _ = fmt.Fprintf(out, "  실패: %d건\n", report.Failed)
			}
			return err
		},
	}

	syncCmd.Flags().BoolVar(&dryRun, "dry-run", false, "실제 변경 없이 동기화 계획만 출력")
	syncCmd.Flags().BoolVar(&deleteExtra, "delete", false, "소스에 없는 대상 파일/객체 삭제")
	syncCmd.Flags().BoolVar(&force, "force", false, "비교를 생략하고 모든 파일 강제 전송")
	syncCmd.Flags().StringVar(&strategy, "strategy", "auto", "비교 전략 (auto, etag, size-mtime)")
	syncCmd.Flags().IntVar(&concurrency, "concurrency", 0, "병렬 워커 수 (기본: 프로파일 또는 4)")
	syncCmd.Flags().Int64Var(&partSize, "part-size", 8, "멀티파트 분할 크기 (MiB)")
	return syncCmd
}
