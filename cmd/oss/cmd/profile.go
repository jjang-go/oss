package cmd

import (
	"fmt"
	"sort"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/internal/config"
)

func newProfileCmd(opts *Options) *cobra.Command {
	profileCmd := &cobra.Command{
		Use:   "profile",
		Short: "Inspect configured storage profiles",
	}

	profileCmd.AddCommand(
		newProfileListCmd(opts),
		newProfileShowCmd(opts),
	)
	return profileCmd
}

func newProfileListCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List registered profiles",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, loc, err := opts.loadConfigAndLocalizer()
			if err != nil {
				return err
			}
			names := make([]string, 0, len(cfg.Profiles))
			for name := range cfg.Profiles {
				names = append(names, name)
			}
			sort.Strings(names)

			if opts.JSONOutput {
				type item struct {
					Name    string `json:"name"`
					Driver  string `json:"driver"`
					Bucket  string `json:"bucket"`
					Default bool   `json:"default"`
				}
				items := make([]item, 0, len(names))
				for _, n := range names {
					p := cfg.Profiles[n]
					items = append(items, item{
						Name:    n,
						Driver:  p.Driver,
						Bucket:  p.Bucket,
						Default: n == cfg.DefaultProfile,
					})
				}
				return writeJSON(cmd.OutOrStdout(), items)
			}

			out := cmd.OutOrStdout()
			if len(names) == 0 {
				_, err := fmt.Fprintln(out, loc.T("cli.profile.empty"))
				return err
			}
			for _, n := range names {
				p := cfg.Profiles[n]
				mark := " "
				if n == cfg.DefaultProfile {
					mark = "*"
				}
				_, _ = fmt.Fprintf(out, "%s %s\t%s\t%s\n", mark, n, p.Driver, p.Bucket)
			}
			return nil
		},
	}
}

func newProfileShowCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "show [profile]",
		Short: "Show profile details with secrets masked",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, loc, err := opts.loadConfigAndLocalizer()
			if err != nil {
				return err
			}
			target := opts.ProfileName
			if len(args) == 1 {
				target = args[0]
			}
			name, prof, err := cfg.ResolveProfile(target)
			if err != nil {
				return err
			}
			masked := prof.Masked()

			if opts.JSONOutput {
				payload := struct {
					Name    string               `json:"name"`
					Profile config.ProfileConfig `json:"profile"`
				}{
					Name:    name,
					Profile: masked,
				}
				return writeJSON(cmd.OutOrStdout(), payload)
			}

			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.name"), name)
			_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.driver"), masked.Driver)
			_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.bucket"), masked.Bucket)
			if masked.Region != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.region"), masked.Region)
			}
			if masked.Endpoint != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.endpoint"), masked.Endpoint)
			}
			if masked.AuthMode != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.auth_mode"), masked.AuthMode)
			}
			if masked.AWSProfile != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.aws_profile"), masked.AWSProfile)
			}
			if masked.SecretRef != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.secret_ref"), masked.SecretRef)
			}
			if masked.SecretKeyEnv != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.secret_key_env"), masked.SecretKeyEnv)
			}
			if masked.AccessKey != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.access_key"), masked.AccessKey)
			}
			if masked.SecretKey != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.secret_key"), masked.SecretKey)
			}
			if masked.SessionToken != "" {
				_, _ = fmt.Fprintf(out, "%s: %s\n", loc.T("cli.profile.header.session_token"), masked.SessionToken)
			}
			return nil
		},
	}
}
