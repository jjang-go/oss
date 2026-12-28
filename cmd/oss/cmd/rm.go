package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func newRmCmd(opts *Options) *cobra.Command {
	var prefix string

	rmCmd := &cobra.Command{
		Use:   "rm [객체키...]",
		Short: "객체 삭제 또는 --prefix로 일괄 삭제",
		RunE: func(cmd *cobra.Command, args []string) error {
			if prefix == "" && len(args) == 0 {
				return fmt.Errorf("삭제할 객체 키 또는 --prefix를 지정하세요")
			}

			store, _, err := opts.openStore(cmd.Context())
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
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "삭제할 객체가 없습니다.")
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

			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), struct {
					Deleted int `json:"deleted"`
					Failed  int `json:"failed"`
				}{
					Deleted: len(keys) - len(delErrs),
					Failed:  len(delErrs),
				})
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "삭제 완료: %d건 (실패: %d건)\n", len(keys)-len(delErrs), len(delErrs))
			if len(delErrs) > 0 {
				return fmt.Errorf("%s 삭제 실패: %w", delErrs[0].Key, delErrs[0].Err)
			}
			return nil
		},
	}

	rmCmd.Flags().StringVar(&prefix, "prefix", "", "해당 프리픽스 아래 모든 객체를 일괄 삭제")
	return rmCmd
}
