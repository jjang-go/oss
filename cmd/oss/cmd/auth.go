package cmd

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/internal/secret"
)

func newAuthCmd(opts *Options) *cobra.Command {
	authCmd := &cobra.Command{
		Use:   "auth",
		Short: "Manage OS keyring secrets and check profile auth configuration",
	}
	authCmd.AddCommand(
		newAuthSetSecretCmd(opts),
		newAuthDeleteSecretCmd(opts),
		newAuthCheckCmd(opts),
	)
	return authCmd
}

func newAuthSetSecretCmd(opts *Options) *cobra.Command {
	var value string

	setCmd := &cobra.Command{
		Use:   "set-secret <profile>",
		Short: "Store a profile secret in the OS keyring",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			account := strings.TrimSpace(args[0])
			if account == "" {
				return fmt.Errorf("profile account name cannot be empty")
			}

			secretVal := value
			if secretVal == "" {
				b, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				secretVal = strings.TrimSpace(string(b))
			}
			if secretVal == "" {
				return fmt.Errorf("secret value is empty (use --value or pipe via stdin)")
			}

			if err := opts.SecretStore.Set(secret.DefaultService, account, secretVal); err != nil {
				return err
			}

			_, loc, _ := opts.loadConfigAndLocalizer()
			ref := fmt.Sprintf("keyring://%s/%s", secret.DefaultService, account)
			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), struct {
					Account string `json:"account"`
					Ref     string `json:"ref"`
					Saved   bool   `json:"saved"`
				}{Account: account, Ref: ref, Saved: true})
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), loc.T("cli.auth.saved", map[string]any{"Ref": ref}))
			return err
		},
	}

	setCmd.Flags().StringVar(&value, "value", "", "Secret value to store (prefer stdin to avoid shell history)")
	return setCmd
}

func newAuthDeleteSecretCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "delete-secret <profile>",
		Short: "Delete a profile secret from the OS keyring",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			account := strings.TrimSpace(args[0])
			if err := opts.SecretStore.Delete(secret.DefaultService, account); err != nil {
				return err
			}
			_, loc, _ := opts.loadConfigAndLocalizer()
			ref := fmt.Sprintf("keyring://%s/%s", secret.DefaultService, account)
			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), struct {
					Account string `json:"account"`
					Ref     string `json:"ref"`
					Deleted bool   `json:"deleted"`
				}{Account: account, Ref: ref, Deleted: true})
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), loc.T("cli.auth.deleted", map[string]any{"Ref": ref}))
			return err
		},
	}
}

func newAuthCheckCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "check [profile]",
		Short: "Verify profile authentication configuration without printing secrets",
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

			resolved, err := prof.ResolveSecrets(opts.SecretStore)
			mode := resolved.AuthMode
			if mode == "" {
				if resolved.SecretKey != "" || resolved.AccessKey != "" {
					mode = "static"
				} else {
					mode = "native"
				}
			}

			if err != nil {
				return err
			}

			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), struct {
					Profile    string `json:"profile"`
					Driver     string `json:"driver"`
					AuthMode   string `json:"authMode"`
					AWSProfile string `json:"awsProfile,omitempty"`
					OK         bool   `json:"ok"`
				}{
					Profile:    name,
					Driver:     resolved.Driver,
					AuthMode:   mode,
					AWSProfile: resolved.AWSProfile,
					OK:         true,
				})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), loc.T("cli.auth.check_ok", map[string]any{
				"Profile": name,
				"Mode":    mode,
			}))
			return err
		},
	}
}
