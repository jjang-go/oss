package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func newLsCmd(opts *Options) *cobra.Command {
	var (
		recursive bool
		limit     int
	)

	lsCmd := &cobra.Command{
		Use:   "ls [prefix]",
		Short: "List objects and virtual directories",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			prefix := ""
			if len(args) == 1 {
				if rKey, ok := parseRemoteRef(args[0]); ok {
					prefix = rKey
				} else {
					prefix = args[0]
				}
			}

			store, _, _, loc, err := opts.openStore(cmd.Context())
			if err != nil {
				return err
			}
			defer store.Close()

			page, err := store.List(cmd.Context(), ossfs.ListOptions{
				Prefix:    prefix,
				Recursive: recursive,
				MaxKeys:   limit,
			})
			if err != nil {
				return err
			}

			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), page)
			}

			out := cmd.OutOrStdout()
			for _, p := range page.Prefixes {
				_, _ = fmt.Fprintf(out, "PRE\t%s\n", p)
			}
			for _, obj := range page.Objects {
				mod := "-"
				if !obj.ModTime.IsZero() {
					mod = obj.ModTime.Local().Format(time.DateTime)
				}
				_, _ = fmt.Fprintf(out, "%s\t%s\t%s\n", mod, formatBytes(obj.Size), obj.Key)
			}
			if page.IsTruncated {
				_, _ = fmt.Fprintln(out, loc.T("cli.ls.truncated"))
			}
			return nil
		},
	}

	lsCmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "List all objects recursively")
	lsCmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of entries to return")
	return lsCmd
}
