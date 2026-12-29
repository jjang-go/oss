package cmd

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/internal/config"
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
	var (
		all    bool
		strict bool
	)

	checkCmd := &cobra.Command{
		Use:   "check [profile]",
		Short: "Verify profile authentication configuration and CSP native readiness without printing secrets",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, loc, err := opts.loadConfigAndLocalizer()
			if err != nil {
				return err
			}

			var targets []string
			if all {
				for name := range cfg.Profiles {
					targets = append(targets, name)
				}
				sort.Strings(targets)
			} else {
				target := opts.ProfileName
				if len(args) == 1 {
					target = args[0]
				}
				name, _, rErr := cfg.ResolveProfile(target)
				if rErr != nil {
					return rErr
				}
				targets = []string{name}
			}

			type checkResult struct {
				Profile     string `json:"profile"`
				Driver      string `json:"driver"`
				AuthMode    string `json:"authMode"`
				AWSProfile  string `json:"awsProfile,omitempty"`
				NativeReady *bool  `json:"nativeReady,omitempty"`
				Source      string `json:"source,omitempty"`
				LoginHint   string `json:"loginHint,omitempty"`
				OK          bool   `json:"ok"`
				Error       string `json:"error,omitempty"`
			}

			results := make([]checkResult, 0, len(targets))
			var firstErr error

			for _, name := range targets {
				prof := cfg.Profiles[name]
				if vErr := prof.Validate(); vErr != nil {
					results = append(results, checkResult{
						Profile:  name,
						Driver:   prof.Driver,
						AuthMode: prof.EffectiveAuthMode(),
						OK:       false,
						Error:    vErr.Error(),
					})
					if firstErr == nil {
						firstErr = vErr
					}
					continue
				}

				resolved, rErr := prof.ResolveSecrets(opts.SecretStore)
				mode := prof.EffectiveAuthMode()
				if rErr != nil {
					results = append(results, checkResult{
						Profile:  name,
						Driver:   prof.Driver,
						AuthMode: mode,
						OK:       false,
						Error:    rErr.Error(),
					})
					if firstErr == nil {
						firstErr = rErr
					}
					continue
				}

				res := checkResult{
					Profile:    name,
					Driver:     resolved.Driver,
					AuthMode:   mode,
					AWSProfile: resolved.AWSProfile,
					OK:         true,
				}
				if mode == "native" {
					probe := config.ProbeNativeAuth(name, resolved)
					ready := probe.Ready
					res.NativeReady = &ready
					res.Source = probe.Source
					res.LoginHint = probe.LoginHint
					if strict && !probe.Ready {
						res.OK = false
						sErr := fmt.Errorf("auth: native credentials not detected for profile %q (run: %s)", name, probe.LoginHint)
						res.Error = sErr.Error()
						if firstErr == nil {
							firstErr = sErr
						}
					}
				}
				results = append(results, res)
			}

			if opts.JSONOutput {
				if all {
					_ = writeJSON(cmd.OutOrStdout(), results)
				} else if len(results) == 1 {
					_ = writeJSON(cmd.OutOrStdout(), results[0])
				}
				return firstErr
			}

			out := cmd.OutOrStdout()
			for _, res := range results {
				if res.Error != "" && res.NativeReady == nil {
					_, _ = fmt.Fprintf(out, "[FAIL] %s: %s\n", res.Profile, res.Error)
					continue
				}
				if res.NativeReady != nil {
					if *res.NativeReady {
						_, _ = fmt.Fprintln(out, loc.T("cli.auth.native_ready", map[string]any{
							"Profile": res.Profile,
							"Mode":    res.AuthMode,
							"Source":  res.Source,
						}))
					} else {
						_, _ = fmt.Fprintln(out, loc.T("cli.auth.native_hint", map[string]any{
							"Profile": res.Profile,
							"Driver":  res.Driver,
							"Hint":    res.LoginHint,
						}))
					}
					continue
				}
				_, _ = fmt.Fprintln(out, loc.T("cli.auth.check_ok", map[string]any{
					"Profile": res.Profile,
					"Mode":    res.AuthMode,
				}))
			}
			return firstErr
		},
	}

	checkCmd.Flags().BoolVar(&all, "all", false, "Check all configured profiles")
	checkCmd.Flags().BoolVar(&strict, "strict", false, "Return non-zero exit status if native credentials are not detected locally")
	return checkCmd
}
