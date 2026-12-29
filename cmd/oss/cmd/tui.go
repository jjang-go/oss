package cmd

import (
	"sort"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/internal/tui"
)

func newTUICmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "tui [prefix]",
		Short: "Launch interactive terminal explorer (Bubbletea)",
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

			cfg, loc, err := opts.loadConfigAndLocalizer()
			if err != nil {
				return err
			}
			activeName, _, err := cfg.ResolveProfile(opts.ProfileName)
			if err != nil {
				return err
			}

			names := make([]string, 0, len(cfg.Profiles))
			for n := range cfg.Profiles {
				names = append(names, n)
			}
			sort.Strings(names)

			entries := make([]tui.ProfileEntry, 0, len(names))
			// 선택된 프로파일을 첫 번째 항목으로 배치해 즉시 열리도록 한다.
			ordered := append([]string{activeName}, names...)
			seen := make(map[string]struct{}, len(names))
			for _, n := range ordered {
				if _, ok := seen[n]; ok {
					continue
				}
				seen[n] = struct{}{}
				resolved, resErr := cfg.Profiles[n].ResolveSecrets(opts.SecretStore)
				if resErr != nil {
					for _, e := range entries {
						_ = e.Store.Close()
					}
					return resErr
				}
				store, openErr := opts.StoreOpener(cmd.Context(), resolved)
				if openErr != nil {
					for _, e := range entries {
						_ = e.Store.Close()
					}
					return openErr
				}
				entries = append(entries, tui.ProfileEntry{Name: n, Store: store})
			}
			defer func() {
				for _, e := range entries {
					_ = e.Store.Close()
				}
			}()

			model := tui.NewModel(entries, prefix, loc)
			p := tea.NewProgram(model, tea.WithAltScreen())
			_, err = p.Run()
			return err
		},
	}
}
