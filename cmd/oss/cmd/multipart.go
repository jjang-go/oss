package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/pkg/ossfs"
)

func newMultipartCmd(opts *Options) *cobra.Command {
	mpCmd := &cobra.Command{
		Use:   "multipart",
		Short: "Inspect and clean up incomplete multipart uploads",
	}
	mpCmd.AddCommand(newMultipartListCmd(opts), newMultipartCleanCmd(opts))
	return mpCmd
}

func newMultipartListCmd(opts *Options) *cobra.Command {
	var prefix string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List incomplete multipart upload sessions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, _, _, loc, err := opts.openStore(cmd.Context())
			if err != nil {
				return err
			}
			defer store.Close()

			lister, ok := ossfs.AsMultipartLister(store)
			if !ok {
				return fmt.Errorf("%w: store does not support MultipartLister", ossfs.ErrNotSupported)
			}
			uploads, err := lister.ListMultipartUploads(cmd.Context(), prefix)
			if err != nil {
				return err
			}
			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), uploads)
			}
			out := cmd.OutOrStdout()
			if len(uploads) == 0 {
				_, _ = fmt.Fprintln(out, loc.T("cli.multipart.empty"))
				return nil
			}
			for _, u := range uploads {
				ts := "-"
				if !u.Initiated.IsZero() {
					ts = u.Initiated.UTC().Format(time.RFC3339)
				}
				_, _ = fmt.Fprintf(out, "%s\t%s\t%s\n", u.Key, u.UploadID, ts)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&prefix, "prefix", "", "Filter incomplete uploads by key prefix")
	return cmd
}

type multipartCleanReport struct {
	Aborted int                         `json:"aborted"`
	Failed  int                         `json:"failed"`
	DryRun  bool                        `json:"dryRun,omitempty"`
	Targets []ossfs.MultipartUploadInfo `json:"targets,omitempty"`
}

func newMultipartCleanCmd(opts *Options) *cobra.Command {
	var (
		prefix    string
		olderThan time.Duration
		dryRun    bool
	)
	cmd := &cobra.Command{
		Use:   "clean",
		Short: "Abort incomplete multipart upload sessions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, _, _, loc, err := opts.openStore(cmd.Context())
			if err != nil {
				return err
			}
			defer store.Close()

			lister, ok := ossfs.AsMultipartLister(store)
			if !ok {
				return fmt.Errorf("%w: store does not support MultipartLister", ossfs.ErrNotSupported)
			}
			uploader, ok := ossfs.AsMultipartUploader(store)
			if !ok {
				return fmt.Errorf("%w: store does not support MultipartUploader", ossfs.ErrNotSupported)
			}

			uploads, err := lister.ListMultipartUploads(cmd.Context(), prefix)
			if err != nil {
				return err
			}

			cutoff := time.Now().UTC().Add(-olderThan)
			targets := make([]ossfs.MultipartUploadInfo, 0, len(uploads))
			for _, u := range uploads {
				if olderThan > 0 && !u.Initiated.IsZero() && u.Initiated.After(cutoff) {
					continue
				}
				targets = append(targets, u)
			}

			report := multipartCleanReport{
				DryRun:  dryRun,
				Targets: targets,
			}
			var firstErr error
			if dryRun {
				report.Aborted = len(targets)
			} else {
				for _, u := range targets {
					if aErr := uploader.AbortMultipart(cmd.Context(), u.Key, u.UploadID); aErr != nil {
						report.Failed++
						if firstErr == nil {
							firstErr = aErr
						}
						continue
					}
					report.Aborted++
				}
			}

			if opts.JSONOutput {
				_ = writeJSON(cmd.OutOrStdout(), report)
				return firstErr
			}
			out := cmd.OutOrStdout()
			if len(targets) == 0 {
				_, _ = fmt.Fprintln(out, loc.T("cli.multipart.empty"))
				return nil
			}
			suffix := ""
			if dryRun {
				suffix = loc.T("cli.cp.dry_run_suffix")
			}
			_, _ = fmt.Fprintf(out, "%s%s\n", loc.T("cli.multipart.clean_summary", map[string]any{
				"Aborted": report.Aborted,
				"Failed":  report.Failed,
			}), suffix)
			return firstErr
		},
	}
	cmd.Flags().StringVar(&prefix, "prefix", "", "Filter incomplete uploads by key prefix")
	cmd.Flags().DurationVar(&olderThan, "older-than", 0, "Only clean uploads initiated before this duration ago (e.g. 24h)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "List matching uploads without aborting them")
	return cmd
}
