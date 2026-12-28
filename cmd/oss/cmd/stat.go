package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

func newStatCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "stat <객체키>",
		Short: "단일 객체 메타데이터 및 체크섬 조회",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := args[0]
			if rKey, ok := parseRemoteRef(key); ok {
				key = rKey
			}

			store, _, err := opts.openStore(cmd.Context())
			if err != nil {
				return err
			}
			defer store.Close()

			info, err := store.Stat(cmd.Context(), key)
			if err != nil {
				return err
			}

			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), info)
			}

			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "키:       %s\n", info.Key)
			_, _ = fmt.Fprintf(out, "크기:     %s (%d bytes)\n", formatBytes(info.Size), info.Size)
			if !info.ModTime.IsZero() {
				_, _ = fmt.Fprintf(out, "수정시각: %s\n", info.ModTime.Local().Format(time.RFC3339))
			}
			if info.ETag != "" {
				_, _ = fmt.Fprintf(out, "ETag:     %s\n", info.ETag)
			}
			if info.ContentType != "" {
				_, _ = fmt.Fprintf(out, "타입:     %s\n", info.ContentType)
			}
			if info.Checksums.MD5 != "" {
				_, _ = fmt.Fprintf(out, "MD5:      %s\n", info.Checksums.MD5)
			}
			if info.Checksums.SHA256 != "" {
				_, _ = fmt.Fprintf(out, "SHA-256:  %s\n", info.Checksums.SHA256)
			}
			if info.Checksums.CRC32C != "" {
				_, _ = fmt.Fprintf(out, "CRC32C:   %s\n", info.Checksums.CRC32C)
			}
			if info.MultipartPartCount > 1 {
				_, _ = fmt.Fprintf(out, "파트수:   %d\n", info.MultipartPartCount)
			}
			return nil
		},
	}
}
