package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func newRmCmd(opts *Options) *cobra.Command {
	var prefix string

	rmCmd := &cobra.Command{
		Use:   "rm [key...]",
		Short: "Delete objects or batch-delete with --prefix",
		RunE: func(cmd *cobra.Command, args []string) error {
			if prefix == "" && len(args) == 0 {
				return fmt.Errorf("specify object keys or --prefix to delete")
			}

			store, _, _, loc, err := opts.openStore(cmd.Context())
			if err != nil {
				return err
			}
			defer store.Close()

			keys := make([]string, 0, len(args))
			for _, a := range args {
				if rKey, ok := parseRemoteRef(a); ok {
					keys = append(keys, rKey)
				} else {
					keys = append(keys, a)
				}
			}

			if prefix != "" {
				if rPref, ok := parseRemoteRef(prefix); ok {
					prefix = rPref
				}
				cursor := ""
				for {
					page, err := store.List(cmd.Context(), ossfs.ListOptions{
						Prefix:    prefix,
						Recursive: true,
						Cursor:    cursor,
					})
					if err != nil {
						return err
					}
					for _, obj := range page.Objects {
						keys = append(keys, obj.Key)
					}
					if !page.IsTruncated || page.NextCursor == "" {
						break
					}
					cursor = page.NextCursor
				}
			}

			if len(keys) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), loc.T("cli.rm.empty"))
				return err
			}

			var delErrs []ossfs.DeleteError
			if len(keys) > 1 {
				if bd, ok := ossfs.AsBatchDeleter(store); ok {
					delErrs, err = bd.DeleteBatch(cmd.Context(), keys)
					if err != nil {
						return err
					}
				} else {
					for _, k := range keys {
						if dErr := store.Delete(cmd.Context(), k); dErr != nil {
							delErrs = append(delErrs, ossfs.DeleteError{Key: k, Err: dErr})
						}
					}
				}
			} else {
				if dErr := store.Delete(cmd.Context(), keys[0]); dErr != nil {
					delErrs = append(delErrs, ossfs.DeleteError{Key: keys[0], Err: dErr})
				}
			}

			deletedCount := len(keys) - len(delErrs)
			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), struct {
					Deleted int `json:"deleted"`
					Failed  int `json:"failed"`
				}{
					Deleted: deletedCount,
					Failed:  len(delErrs),
				})
			}

			_, _ = fmt.Fprintln(cmd.OutOrStdout(), loc.T("cli.rm.summary", map[string]any{
				"Deleted": deletedCount,
				"Failed":  len(delErrs),
			}))
			if len(delErrs) > 0 {
				return fmt.Errorf("failed to delete %s: %w", delErrs[0].Key, delErrs[0].Err)
			}
			return nil
		},
	}

	rmCmd.Flags().StringVar(&prefix, "prefix", "", "Delete all objects under the given prefix")
	return rmCmd
}
