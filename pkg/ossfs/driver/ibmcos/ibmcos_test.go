package ibmcos_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/ibmcos"
)

type stubObj struct {
	data        []byte
	etag        string
	contentType string
	cacheCtrl   string
	meta        map[string]string
}

func startFakeIAMServer(t *testing.T, gotToken *bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			*gotToken = true
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "mock-ibm-oauth-token",
				"token_type":   "Bearer",
				"expires_in":   3600,
				"expiration":   time.Now().Add(time.Hour).Unix(),
			})
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
}

func startFakeCOSServer(t *testing.T) (*httptest.Server, *string) {
	t.Helper()
	var mu sync.Mutex
	objects := make(map[string]*stubObj)
	uploads := make(map[string]struct {
		key   string
		parts map[int][]byte
	})
	lastAuth := ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastAuth = r.Header.Get("Authorization")
		mu.Unlock()

		// Path-style: /{bucket}/{key...}
		trimmed := strings.TrimPrefix(r.URL.Path, "/")
		slash := strings.Index(trimmed, "/")
		key := ""
		if slash >= 0 {
			key = trimmed[slash+1:]
		}
		q := r.URL.Query()

		// BatchDelete: POST /{bucket}?delete
		if r.Method == http.MethodPost && q.Has("delete") {
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				Objects []struct {
					Key string `xml:"Key"`
				} `xml:"Object"`
			}
			_ = xml.Unmarshal(raw, &req)
			mu.Lock()
			for _, o := range req.Objects {
				delete(objects, o.Key)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></DeleteResult>`))
			return
		}

		// ListMultipartUploads: GET /{bucket}?uploads
		if r.Method == http.MethodGet && q.Has("uploads") {
			mu.Lock()
			var b strings.Builder
			b.WriteString(`<ListMultipartUploadsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><IsTruncated>false</IsTruncated>`)
			for id, u := range uploads {
				fmt.Fprintf(&b, `<Upload><Key>%s</Key><UploadId>%s</UploadId><Initiated>%s</Initiated></Upload>`,
					u.key, id, time.Now().UTC().Format(time.RFC3339))
			}
			b.WriteString(`</ListMultipartUploadsResult>`)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(b.String()))
			return
		}

		// ListObjectsV2: GET /{bucket}?list-type=2
		if r.Method == http.MethodGet && q.Get("list-type") == "2" {
			prefix := q.Get("prefix")
			mu.Lock()
			var b strings.Builder
			b.WriteString(`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><IsTruncated>false</IsTruncated>`)
			for k, o := range objects {
				if prefix != "" && !strings.HasPrefix(k, prefix) {
					continue
				}
				fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>%d</Size><ETag>"%s"</ETag><LastModified>%s</LastModified></Contents>`,
					k, len(o.data), o.etag, time.Now().UTC().Format(time.RFC3339))
			}
			b.WriteString(`</ListBucketResult>`)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(b.String()))
			return
		}

		// CreateMultipartUpload: POST /{bucket}/{key}?uploads
		if r.Method == http.MethodPost && q.Has("uploads") {
			mu.Lock()
			uploads["ibm-uid-1"] = struct {
				key   string
				parts map[int][]byte
			}{key: key, parts: make(map[int][]byte)}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<InitiateMultipartUploadResult><Key>%s</Key><UploadId>ibm-uid-1</UploadId></InitiateMultipartUploadResult>`, key)
			return
		}

		// UploadPart / ListParts / Complete / Abort
		if uploadID := q.Get("uploadId"); uploadID != "" {
			switch r.Method {
			case http.MethodPut:
				pn, _ := strconv.Atoi(q.Get("partNumber"))
				data, _ := io.ReadAll(r.Body)
				mu.Lock()
				u := uploads[uploadID]
				u.parts[pn] = data
				uploads[uploadID] = u
				mu.Unlock()
				w.Header().Set("ETag", `"part-etag-1"`)
				w.WriteHeader(http.StatusOK)
				return
			case http.MethodGet:
				mu.Lock()
				u := uploads[uploadID]
				var b strings.Builder
				b.WriteString(`<ListPartsResult><IsTruncated>false</IsTruncated>`)
				for pn, d := range u.parts {
					fmt.Fprintf(&b, `<Part><PartNumber>%d</PartNumber><ETag>"part-etag-1"</ETag><Size>%d</Size></Part>`, pn, len(d))
				}
				b.WriteString(`</ListPartsResult>`)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(b.String()))
				return
			case http.MethodPost:
				mu.Lock()
				u := uploads[uploadID]
				var merged []byte
				for i := 1; i <= len(u.parts); i++ {
					merged = append(merged, u.parts[i]...)
				}
				objects[u.key] = &stubObj{data: merged, etag: "mp-etag"}
				delete(uploads, uploadID)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(`<CompleteMultipartUploadResult><ETag>"mp-etag"</ETag></CompleteMultipartUploadResult>`))
				return
			case http.MethodDelete:
				mu.Lock()
				delete(uploads, uploadID)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}

		// CopyObject: PUT /{bucket}/{key} with x-amz-copy-source
		if r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "" {
			src := strings.TrimPrefix(r.Header.Get("X-Amz-Copy-Source"), "/")
			if idx := strings.Index(src, "/"); idx >= 0 {
				src = src[idx+1:]
			}
			mu.Lock()
			sObj, ok := objects[src]
			if !ok {
				mu.Unlock()
				w.WriteHeader(http.StatusNotFound)
				return
			}
			meta := make(map[string]string)
			if strings.EqualFold(r.Header.Get("X-Amz-Metadata-Directive"), "REPLACE") {
				for hk, hv := range r.Header {
					lk := strings.ToLower(hk)
					if strings.HasPrefix(lk, "x-amz-meta-") && len(hv) > 0 {
						meta[strings.TrimPrefix(lk, "x-amz-meta-")] = hv[0]
					}
				}
			} else {
				for mk, mv := range sObj.meta {
					meta[mk] = mv
				}
			}
			objects[key] = &stubObj{
				data:        append([]byte(nil), sObj.data...),
				etag:        "copied-etag",
				contentType: r.Header.Get("Content-Type"),
				cacheCtrl:   r.Header.Get("Cache-Control"),
				meta:        meta,
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"copied-etag"</ETag></CopyObjectResult>`))
			return
		}

		// Put / Head / Get / Delete
		switch r.Method {
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			meta := make(map[string]string)
			for hk, hv := range r.Header {
				lk := strings.ToLower(hk)
				if strings.HasPrefix(lk, "x-amz-meta-") && len(hv) > 0 {
					meta[strings.TrimPrefix(lk, "x-amz-meta-")] = hv[0]
				}
			}
			mu.Lock()
			objects[key] = &stubObj{
				data:        data,
				etag:        "d41d8cd98f00b204e9800998ecf8427e",
				contentType: r.Header.Get("Content-Type"),
				cacheCtrl:   r.Header.Get("Cache-Control"),
				meta:        meta,
			}
			mu.Unlock()
			w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			mu.Lock()
			o, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(o.data)))
			w.Header().Set("ETag", `"`+o.etag+`"`)
			w.Header().Set("Content-Type", o.contentType)
			w.Header().Set("Cache-Control", o.cacheCtrl)
			for mk, mv := range o.meta {
				w.Header().Set("x-amz-meta-"+mk, mv)
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			mu.Lock()
			o, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(o.data)))
			w.Header().Set("ETag", `"`+o.etag+`"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(o.data)
		case http.MethodDelete:
			mu.Lock()
			delete(objects, key)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return srv, &lastAuth
}

func TestIBMCOSIAMAuthAndOperations(t *testing.T) {
	gotToken := false
	iamSrv := startFakeIAMServer(t, &gotToken)
	defer iamSrv.Close()
	cosSrv, lastAuth := startFakeCOSServer(t)
	defer cosSrv.Close()

	ctx := context.Background()
	store, err := ibmcos.New(ctx, ibmcos.Options{
		Bucket:            "ibm-test-bucket",
		Region:            "us-south",
		Endpoint:          cosSrv.URL,
		AuthEndpoint:      iamSrv.URL,
		ServiceInstanceID: "crn:v1:bluemix:public:cloud-object-storage:global:a/test::",
		UsePathStyle:      true,
		Auth: ossfs.AuthConfig{
			Mode:      "static",
			SecretKey: "mock-iam-api-key",
		},
	})
	require.NoError(t, err)
	defer store.Close()

	// IAM OAuth 모드에서는 Presign이 ErrNotSupported여야 한다.
	_, err = store.PresignGet(ctx, "docs/a.txt", time.Minute)
	assert.ErrorIs(t, err, ossfs.ErrNotSupported)
	assert.False(t, store.CanPresign())

	payload := []byte("hello ibm cos")
	_, err = store.Put(ctx, "docs/a.txt", bytes.NewReader(payload), ossfs.PutOptions{
		ContentType:    "text/plain",
		ContentLength:  int64(len(payload)),
		ChecksumSHA256: "sha256-ibm",
		System:         ossfs.SystemMetadata{CacheControl: "max-age=60"},
		Metadata:       map[string]string{"owner": "ibm", "note": "한글메모"},
	})
	require.NoError(t, err)
	assert.True(t, gotToken)
	assert.Contains(t, *lastAuth, "Bearer mock-ibm-oauth-token")

	st, err := store.Stat(ctx, "docs/a.txt")
	require.NoError(t, err)
	assert.Equal(t, int64(len(payload)), st.Size)
	assert.Equal(t, "max-age=60", st.CacheControl)
	assert.Equal(t, "ibm", st.Metadata["owner"])
	assert.Equal(t, "한글메모", st.Metadata["note"])
	assert.Equal(t, "sha256-ibm", st.Checksums.SHA256)

	updated, err := store.UpdateMetadata(ctx, "docs/a.txt", ossfs.MetadataUpdateOptions{
		Metadata:   map[string]string{"owner": "cloud"},
		DeleteKeys: []string{"note"},
	})
	require.NoError(t, err)
	assert.Equal(t, "cloud", updated.Metadata["owner"])
	assert.Empty(t, updated.Metadata["note"])
	assert.Equal(t, "sha256-ibm", updated.Checksums.SHA256)

	page, err := store.List(ctx, ossfs.ListOptions{Prefix: "docs/", Recursive: true})
	require.NoError(t, err)
	require.Len(t, page.Objects, 1)

	rc, _, err := store.Get(ctx, "docs/a.txt", ossfs.GetOptions{RangeEnd: -1})
	require.NoError(t, err)
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	assert.Equal(t, payload, got)

	_, err = store.Copy(ctx, "docs/a.txt", "docs/copy.txt", ossfs.CopyOptions{})
	require.NoError(t, err)

	uid, err := store.CreateMultipart(ctx, "mp/item.bin", ossfs.MultipartInitOptions{})
	require.NoError(t, err)
	p1, err := store.UploadPart(ctx, "mp/item.bin", uid, 1, bytes.NewReader([]byte("chunk1")), 6, "")
	require.NoError(t, err)
	ups, err := store.ListMultipartUploads(ctx, "mp/")
	require.NoError(t, err)
	require.Len(t, ups, 1)
	parts, err := store.ListParts(ctx, "mp/item.bin", uid)
	require.NoError(t, err)
	require.Len(t, parts, 1)
	_, err = store.CompleteMultipart(ctx, "mp/item.bin", uid, []ossfs.CompletedPart{p1}, ossfs.MultipartInitOptions{})
	require.NoError(t, err)

	delErrs, err := store.DeleteBatch(ctx, []string{"docs/a.txt", "docs/copy.txt"})
	require.NoError(t, err)
	assert.Empty(t, delErrs)

	_, err = store.Stat(ctx, "docs/a.txt")
	assert.ErrorIs(t, err, ossfs.ErrNotFound)
}

func TestIBMCOSHMACPresign(t *testing.T) {
	store, err := ibmcos.New(context.Background(), ibmcos.Options{
		Bucket:       "hmac-bucket",
		Region:       "us-south",
		Endpoint:     "https://s3.us-south.cloud-object-storage.appdomain.cloud",
		UsePathStyle: true,
		Auth: ossfs.AuthConfig{
			Mode:      "static",
			AccessKey: "test-hmac-ak",
			SecretKey: "test-hmac-sk",
		},
	})
	require.NoError(t, err)
	defer store.Close()

	assert.True(t, store.CanPresign())
	u, err := store.PresignGet(context.Background(), "docs/a.txt", 5*time.Minute)
	require.NoError(t, err)
	assert.Contains(t, u, "X-Amz-Signature=")
}
