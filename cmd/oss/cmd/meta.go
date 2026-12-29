package cmd

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/jjang-go/oss/internal/i18n"
	"github.com/jjang-go/oss/pkg/ossfs"
)

func newMetaCmd(opts *Options) *cobra.Command {
	metaCmd := &cobra.Command{
		Use:   "meta",
		Short: "Inspect or update object system and user metadata without re-uploading content",
	}
	metaCmd.AddCommand(newMetaGetCmd(opts), newMetaSetCmd(opts))
	return metaCmd
}

func newMetaGetCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "get <key>",
		Short: "Display 3-tier metadata for an object",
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
			printThreeTierMetadata(cmd.OutOrStdout(), loc, info)
			return nil
		},
	}
}

func newMetaSetCmd(opts *Options) *cobra.Command {
	var (
		contentType        string
		cacheControl       string
		contentDisposition string
		contentEncoding    string
		contentLanguage    string
		expiresRaw         string
		replaceSystem      bool
		metaPairs          []string
		unsetKeys          []string
		replaceUser        bool
	)

	setCmd := &cobra.Command{
		Use:   "set <key>",
		Short: "Update object system headers and user metadata in place",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := args[0]
			if rKey, ok := parseRemoteRef(key); ok {
				key = rKey
			}

			patchMeta, err := parseKeyValuePairs(metaPairs)
			if err != nil {
				return err
			}

			var sys ossfs.SystemMetadata
			sys.ContentType = contentType
			sys.CacheControl = cacheControl
			sys.ContentDisposition = contentDisposition
			sys.ContentEncoding = contentEncoding
			sys.ContentLanguage = contentLanguage
			if expiresRaw != "" {
				t, pErr := parseExpiresFlag(expiresRaw)
				if pErr != nil {
					return pErr
				}
				sys.Expires = &t
			}

			store, _, _, loc, err := opts.openStore(cmd.Context())
			if err != nil {
				return err
			}
			defer store.Close()

			updater, ok := ossfs.AsMetadataUpdater(store)
			if !ok {
				return fmt.Errorf("%w: store does not support MetadataUpdater", ossfs.ErrNotSupported)
			}

			updated, err := updater.UpdateMetadata(cmd.Context(), key, ossfs.MetadataUpdateOptions{
				System:          sys,
				ReplaceSystem:   replaceSystem,
				Metadata:        patchMeta,
				ReplaceMetadata: replaceUser,
				DeleteKeys:      unsetKeys,
			})
			if err != nil {
				return err
			}
			if opts.JSONOutput {
				return writeJSON(cmd.OutOrStdout(), updated)
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), loc.T("cli.meta.updated", map[string]any{"Key": updated.Key}))
			printThreeTierMetadata(cmd.OutOrStdout(), loc, updated)
			return nil
		},
	}

	setCmd.Flags().StringVar(&contentType, "content-type", "", "Set Content-Type header")
	setCmd.Flags().StringVar(&cacheControl, "cache-control", "", "Set Cache-Control header")
	setCmd.Flags().StringVar(&contentDisposition, "content-disposition", "", "Set Content-Disposition header")
	setCmd.Flags().StringVar(&contentEncoding, "content-encoding", "", "Set Content-Encoding header")
	setCmd.Flags().StringVar(&contentLanguage, "content-language", "", "Set Content-Language header")
	setCmd.Flags().StringVar(&expiresRaw, "expires", "", "Set Expires header (RFC3339 or HTTP-date)")
	setCmd.Flags().BoolVar(&replaceSystem, "replace-system", false, "Replace all HTTP system headers instead of merging")
	setCmd.Flags().StringArrayVar(&metaPairs, "meta", nil, "User metadata key=value pair to set (repeatable)")
	setCmd.Flags().StringArrayVar(&unsetKeys, "unset", nil, "User metadata key to delete (repeatable)")
	setCmd.Flags().BoolVar(&replaceUser, "replace", false, "Replace all user metadata instead of merging")
	return setCmd
}

func printThreeTierMetadata(out io.Writer, loc *i18n.Localizer, info ossfs.ObjectInfo) {
	_, _ = fmt.Fprintf(out, "[%s]\n", loc.T("cli.meta.section_system"))
	if info.ContentType != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.type"), info.ContentType)
	}
	if info.CacheControl != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.cache_control"), info.CacheControl)
	}
	if info.ContentDisposition != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.content_disposition"), info.ContentDisposition)
	}
	if info.ContentEncoding != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.content_encoding"), info.ContentEncoding)
	}
	if info.ContentLanguage != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.content_language"), info.ContentLanguage)
	}
	if info.Expires != nil {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.expires"), info.Expires.UTC().Format(time.RFC3339))
	}

	_, _ = fmt.Fprintf(out, "[%s]\n", loc.T("cli.meta.section_operational"))
	_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.key"), info.Key)
	_, _ = fmt.Fprintf(out, "  %s: %s (%d bytes)\n", loc.T("cli.stat.size"), formatBytes(info.Size), info.Size)
	if !info.ModTime.IsZero() {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.mod_time"), info.ModTime.Local().Format(time.RFC3339))
	}
	if info.ETag != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.etag"), info.ETag)
	}
	if info.StorageClass != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.storage_class"), info.StorageClass)
	}
	if info.VersionID != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.version_id"), info.VersionID)
	}
	if info.Encryption != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.encryption"), info.Encryption)
	}
	if info.Checksums.MD5 != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.md5"), info.Checksums.MD5)
	}
	if info.Checksums.SHA256 != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.sha256"), info.Checksums.SHA256)
	}
	if info.Checksums.CRC32C != "" {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", loc.T("cli.stat.crc32c"), info.Checksums.CRC32C)
	}

	_, _ = fmt.Fprintf(out, "[%s]\n", loc.T("cli.meta.section_user"))
	if len(info.Metadata) == 0 {
		_, _ = fmt.Fprintf(out, "  %s\n", loc.T("cli.meta.empty_user"))
		return
	}
	keys := make([]string, 0, len(info.Metadata))
	for k := range info.Metadata {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", k, info.Metadata[k])
	}
}

func parseKeyValuePairs(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(pairs))
	for _, raw := range pairs {
		idx := strings.IndexByte(raw, '=')
		if idx <= 0 {
			return nil, fmt.Errorf("%w: expected key=value pair, got %q", ossfs.ErrMetadataInvalid, raw)
		}
		k := strings.ToLower(strings.TrimSpace(raw[:idx]))
		if k == "" {
			return nil, fmt.Errorf("%w: metadata key cannot be empty in %q", ossfs.ErrMetadataInvalid, raw)
		}
		if ossfs.IsInternalMetaKey(k) {
			return nil, fmt.Errorf("%w: metadata key %q is reserved for internal use", ossfs.ErrMetadataInvalid, k)
		}
		out[k] = raw[idx+1:]
	}
	return out, nil
}

func parseExpiresFlag(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := http.ParseTime(s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("%w: invalid --expires timestamp %q (use RFC3339 or HTTP-date)", ossfs.ErrMetadataInvalid, raw)
}
