package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

func newStatCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "stat <key>",
		Short: "Inspect object metadata and checksums",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := args[0]
			if rKey, ok := parseRemoteRef(key); ok {
				key = rKey
			}

			store, _, _, loc, err := opts.openStore(cmd.Context())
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
			_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.stat.key"), info.Key)
			_, _ = fmt.Fprintf(out, "%s: %s (%d bytes)\n", loc.T("cli.stat.size"), formatBytes(info.Size), info.Size)
			if !info.ModTime.IsZero() {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.stat.mod_time"), info.ModTime.Local().Format(time.RFC3339))
			}
			if info.ETag != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.stat.etag"), info.ETag)
			}
			if info.ContentType != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.stat.type"), info.ContentType)
			}
			if info.Checksums.MD5 != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.stat.md5"), info.Checksums.MD5)
			}
			if info.Checksums.SHA256 != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.stat.sha256"), info.Checksums.SHA256)
			}
			if info.Checksums.CRC32C != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.stat.crc32c"), info.Checksums.CRC32C)
			}
			if info.MultipartPartCount > 1 {
				_, _ = fmt.Fprintf(out, "%s: %d\n", loc.T("cli.stat.parts"), info.MultipartPartCount)
			}
			return nil
		},
	}
}
