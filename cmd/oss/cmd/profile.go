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
		Short: "설정된 스토리지 프로파일 조회",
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
		Short: "등록된 프로파일 목록 표시",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := opts.ConfigLoader(opts.ConfigPath)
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
				_, err := fmt.Fprintln(out, "등록된 프로파일이 없습니다.")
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
		Use:   "show [프로파일명]",
		Short: "프로파일 상세 정보 표시 (비밀키 마스킹)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.ConfigLoader(opts.ConfigPath)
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
			_, _ = fmt.Fprintf(out, "프로파일: %s\n", name)
			_, _ = fmt.Fprintf(out, "드라이버: %s\n", masked.Driver)
			_, _ = fmt.Fprintf(out, "버킷:     %s\n", masked.Bucket)
			if masked.Region != "" {
				_, _ = fmt.Fprintf(out, "리전:     %s\n", masked.Region)
			}
			if masked.Endpoint != "" {
				_, _ = fmt.Fprintf(out, "엔드포인트: %s\n", masked.Endpoint)
			}
			if masked.AccessKey != "" {
				_, _ = fmt.Fprintf(out, "액세스키: %s\n", masked.AccessKey)
			}
			if masked.SecretKey != "" {
				_, _ = fmt.Fprintf(out, "비밀키:   %s\n", masked.SecretKey)
			}
			if masked.SessionToken != "" {
				_, _ = fmt.Fprintf(out, "세션토큰: %s\n", masked.SessionToken)
			}
			return nil
		},
	}
}
