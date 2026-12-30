package oci_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jjang-go/oss/pkg/ossfs"
	"github.com/jjang-go/oss/pkg/ossfs/driver/oci"
)

type stubObj struct {
	data        []byte
	etag        string
	contentType string
	cacheCtrl   string
	meta        map[string]string
}

type fakeOCIServer struct {
	mu      sync.Mutex
	objects map[string]*stubObj
	uploads map[string]struct {
		key   string
		parts map[int][]byte
	}
	lastPARAccess string
}

func newFakeOCIServer(t *testing.T) *httptest.Server {
	t.Helper()
	f := &fakeOCIServer{
		objects: make(map[string]*stubObj),
		uploads: make(map[string]struct {
			key   string
			parts map[int][]byte
		}),
	}

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path

		// GET /n (GetNamespace)
		if r.Method == http.MethodGet && (p == "/n" || p == "/n/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`"demo-ns"`))
			return
		}

		// GET /workRequests/{id} (WorkRequest)
		if r.Method == http.MethodGet && strings.HasPrefix(p, "/workRequests/") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":     "wr-1",
				"status": "COMPLETED",
			})
			return
		}

		// POST /n/{ns}/b/{bucket}/actions/copyObject
		if r.Method == http.MethodPost && strings.HasSuffix(p, "/actions/copyObject") {
			var req struct {
				SourceObjectName          string            `json:"sourceObjectName"`
				DestinationObjectName     string            `json:"destinationObjectName"`
				DestinationObjectMetadata map[string]string `json:"destinationObjectMetadata"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.mu.Lock()
			src, ok := f.objects[req.SourceObjectName]
			if !ok {
				f.mu.Unlock()
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"ObjectNotFound","message":"not found"}`))
				return
			}
			metaCopy := make(map[string]string)
			if req.DestinationObjectMetadata != nil {
				for k, v := range req.DestinationObjectMetadata {
					metaCopy[strings.TrimPrefix(strings.ToLower(k), "opc-meta-")] = v
				}
			} else {
				for k, v := range src.meta {
					metaCopy[k] = v
				}
			}
			f.objects[req.DestinationObjectName] = &stubObj{
				data:        append([]byte(nil), src.data...),
				etag:        "copied-etag",
				contentType: src.contentType,
				cacheCtrl:   src.cacheCtrl,
				meta:        metaCopy,
			}
			f.mu.Unlock()
			w.Header().Set("opc-work-request-id", "wr-1")
			w.WriteHeader(http.StatusAccepted)
			return
		}

		// POST /n/{ns}/b/{bucket}/p (CreatePAR)
		if r.Method == http.MethodPost && (strings.HasSuffix(p, "/p") || strings.HasSuffix(p, "/p/")) {
			var body struct {
				AccessType string `json:"accessType"`
				ObjectName string `json:"objectName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.lastPARAccess = body.AccessType
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "par-1",
				"name":        "par",
				"accessUri":   "/p/secret-token/n/demo-ns/b/test-bucket/o/" + body.ObjectName,
				"accessType":  body.AccessType,
				"objectName":  body.ObjectName,
				"timeCreated": time.Now().UTC().Format(time.RFC3339),
				"timeExpires": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
			})
			return
		}

		// Multipart: /n/{ns}/b/{bucket}/u...
		if idx := strings.Index(p, "/u"); idx >= 0 {
			rest := p[idx:]
			uploadID := r.URL.Query().Get("uploadId")
			switch {
			case r.Method == http.MethodPost && rest == "/u":
				var body struct {
					Object string `json:"object"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				f.mu.Lock()
				f.uploads["uid-1"] = struct {
					key   string
					parts map[int][]byte
				}{key: body.Object, parts: make(map[int][]byte)}
				f.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"namespace": "demo-ns",
					"bucket":    "test-bucket",
					"object":    body.Object,
					"uploadId":  "uid-1",
				})
				return
			case r.Method == http.MethodGet && rest == "/u" && uploadID == "":
				f.mu.Lock()
				items := make([]map[string]any, 0, len(f.uploads))
				for id, u := range f.uploads {
					items = append(items, map[string]any{
						"namespace":   "demo-ns",
						"bucket":      "test-bucket",
						"object":      u.key,
						"uploadId":    id,
						"timeCreated": time.Now().UTC().Format(time.RFC3339),
					})
				}
				f.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(items)
				return
			case r.Method == http.MethodPut && strings.HasPrefix(rest, "/u/"):
				data, _ := io.ReadAll(r.Body)
				partNum := 1
				if r.URL.Query().Get("uploadPartNum") == "2" {
					partNum = 2
				}
				f.mu.Lock()
				u := f.uploads[uploadID]
				u.parts[partNum] = data
				f.uploads[uploadID] = u
				f.mu.Unlock()
				w.Header().Set("ETag", `"part-etag"`)
				w.WriteHeader(http.StatusOK)
				return
			case r.Method == http.MethodGet && strings.HasPrefix(rest, "/u/"):
				f.mu.Lock()
				u := f.uploads[uploadID]
				items := make([]map[string]any, 0, len(u.parts))
				for pn, d := range u.parts {
					items = append(items, map[string]any{
						"etag":       "part-etag",
						"md5":        base64.StdEncoding.EncodeToString(md5Sum(d)),
						"size":       len(d),
						"partNumber": pn,
					})
				}
				f.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(items)
				return
			case r.Method == http.MethodPost && strings.HasPrefix(rest, "/u/"):
				f.mu.Lock()
				u := f.uploads[uploadID]
				var combined []byte
				for i := 1; i <= len(u.parts); i++ {
					combined = append(combined, u.parts[i]...)
				}
				f.objects[u.key] = &stubObj{data: combined, etag: "mp-etag"}
				delete(f.uploads, uploadID)
				f.mu.Unlock()
				w.Header().Set("ETag", `"mp-etag"`)
				w.WriteHeader(http.StatusOK)
				return
			case r.Method == http.MethodDelete && strings.HasPrefix(rest, "/u/"):
				f.mu.Lock()
				delete(f.uploads, uploadID)
				f.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}

		// ListObjects: GET /n/{ns}/b/{bucket}/o
		if r.Method == http.MethodGet && strings.HasSuffix(p, "/o") {
			prefix := r.URL.Query().Get("prefix")
			f.mu.Lock()
			var objs []map[string]any
			for k, o := range f.objects {
				if prefix != "" && !strings.HasPrefix(k, prefix) {
					continue
				}
				objs = append(objs, map[string]any{
					"name":         k,
					"size":         len(o.data),
					"etag":         o.etag,
					"md5":          base64.StdEncoding.EncodeToString(md5Sum(o.data)),
					"timeModified": time.Now().UTC().Format(time.RFC3339),
					"storageTier":  "Standard",
				})
			}
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"objects": objs, "prefixes": []string{}})
			return
		}

		// Object operations: /n/{ns}/b/{bucket}/o/{key}
		if idx := strings.Index(p, "/o/"); idx >= 0 {
			key := p[idx+3:]
			switch r.Method {
			case http.MethodPut:
				data, _ := io.ReadAll(r.Body)
				meta := make(map[string]string)
				for hk, hv := range r.Header {
					lk := strings.ToLower(hk)
					if strings.HasPrefix(lk, "opc-meta-") && len(hv) > 0 {
						meta[strings.TrimPrefix(lk, "opc-meta-")] = hv[0]
					}
				}
				f.mu.Lock()
				f.objects[key] = &stubObj{
					data:        data,
					etag:        "etag-1",
					contentType: r.Header.Get("Content-Type"),
					cacheCtrl:   r.Header.Get("Cache-Control"),
					meta:        meta,
				}
				f.mu.Unlock()
				w.Header().Set("ETag", `"etag-1"`)
				w.Header().Set("opc-content-md5", base64.StdEncoding.EncodeToString(md5Sum(data)))
				w.WriteHeader(http.StatusOK)
				return
			case http.MethodHead:
				f.mu.Lock()
				o, ok := f.objects[key]
				f.mu.Unlock()
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Length", stringInt(len(o.data)))
				w.Header().Set("ETag", `"`+o.etag+`"`)
				w.Header().Set("Content-Type", o.contentType)
				w.Header().Set("Cache-Control", o.cacheCtrl)
				w.Header().Set("Storage-Tier", "Standard")
				w.Header().Set("Content-MD5", base64.StdEncoding.EncodeToString(md5Sum(o.data)))
				for mk, mv := range o.meta {
					w.Header().Set("opc-meta-"+mk, mv)
				}
				w.WriteHeader(http.StatusOK)
				return
			case http.MethodGet:
				f.mu.Lock()
				o, ok := f.objects[key]
				f.mu.Unlock()
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"code":"ObjectNotFound","message":"not found"}`))
					return
				}
				w.Header().Set("Content-Length", stringInt(len(o.data)))
				w.Header().Set("ETag", `"`+o.etag+`"`)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(o.data)
				return
			case http.MethodDelete:
				f.mu.Lock()
				_, ok := f.objects[key]
				delete(f.objects, key)
				f.mu.Unlock()
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}

		w.WriteHeader(http.StatusNotFound)
	}))
}

func md5Sum(b []byte) []byte {
	s := md5.Sum(b)
	return s[:]
}

func stringInt(n int) string {
	return string(bytes.TrimSpace([]byte(jsonNumber(n))))
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func generateTestConfigProvider(t *testing.T) common.ConfigurationProvider {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der := x509.MarshalPKCS1PrivateKey(priv)
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}))
	return common.NewRawConfigurationProvider(
		"ocid1.tenancy.oc1..test",
		"ocid1.user.oc1..test",
		"ap-seoul-1",
		"00:11:22:33:44:55:66:77:88:99:aa:bb:cc:dd:ee:ff",
		pemStr,
		nil,
	)
}

func TestOCIDriverCRUDCopyMetadataMultipartAndPAR(t *testing.T) {
	srv := newFakeOCIServer(t)
	defer srv.Close()

	ctx := context.Background()
	store, err := oci.New(ctx, oci.Options{
		Bucket:         "test-bucket",
		Region:         "ap-seoul-1",
		Endpoint:       srv.URL,
		ConfigProvider: generateTestConfigProvider(t),
		PollInterval:   5 * time.Millisecond,
	})
	require.NoError(t, err)
	defer store.Close()

	// Put / Stat / Get / List
	payload := []byte("hello oracle oci")
	_, err = store.Put(ctx, "docs/hello.txt", bytes.NewReader(payload), ossfs.PutOptions{
		ContentType:    "text/plain",
		ContentLength:  int64(len(payload)),
		ChecksumSHA256: "abc123",
		System:         ossfs.SystemMetadata{CacheControl: "max-age=60"},
		Metadata:       map[string]string{"owner": "alice", "note": "한글메모"},
	})
	require.NoError(t, err)

	st, err := store.Stat(ctx, "docs/hello.txt")
	require.NoError(t, err)
	assert.Equal(t, int64(len(payload)), st.Size)
	assert.Equal(t, "max-age=60", st.CacheControl)
	assert.Equal(t, "alice", st.Metadata["owner"])
	assert.Equal(t, "한글메모", st.Metadata["note"])
	assert.Equal(t, "abc123", st.Checksums.SHA256)
	assert.Equal(t, "Standard", st.StorageClass)

	rc, _, err := store.Get(ctx, "docs/hello.txt", ossfs.GetOptions{RangeEnd: -1})
	require.NoError(t, err)
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	require.NoError(t, err)
	assert.Equal(t, payload, got)

	page, err := store.List(ctx, ossfs.ListOptions{Prefix: "docs/", Recursive: true})
	require.NoError(t, err)
	require.Len(t, page.Objects, 1)

	// ServerSideCopier
	copied, err := store.Copy(ctx, "docs/hello.txt", "docs/copy.txt", ossfs.CopyOptions{})
	require.NoError(t, err)
	assert.Equal(t, "docs/copy.txt", copied.Key)

	// MetadataUpdater (oss-sha256 보존 확인)
	updated, err := store.UpdateMetadata(ctx, "docs/hello.txt", ossfs.MetadataUpdateOptions{
		Metadata:   map[string]string{"owner": "bob"},
		DeleteKeys: []string{"note"},
	})
	require.NoError(t, err)
	assert.Equal(t, "bob", updated.Metadata["owner"])
	assert.Empty(t, updated.Metadata["note"])
	assert.Equal(t, "abc123", updated.Checksums.SHA256)

	// Presigner (PAR)
	getURL, err := store.PresignGet(ctx, "docs/hello.txt", time.Minute)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(getURL, srv.URL+"/p/"))

	// MultipartUploader + MultipartLister
	uid, err := store.CreateMultipart(ctx, "mp/file.bin", ossfs.MultipartInitOptions{})
	require.NoError(t, err)
	p1, err := store.UploadPart(ctx, "mp/file.bin", uid, 1, bytes.NewReader([]byte("part1-")), 6, "")
	require.NoError(t, err)
	uploads, err := store.ListMultipartUploads(ctx, "mp/")
	require.NoError(t, err)
	require.Len(t, uploads, 1)
	parts, err := store.ListParts(ctx, "mp/file.bin", uid)
	require.NoError(t, err)
	require.Len(t, parts, 1)
	_, err = store.CompleteMultipart(ctx, "mp/file.bin", uid, []ossfs.CompletedPart{p1}, ossfs.MultipartInitOptions{})
	require.NoError(t, err)

	// BatchDeleter + 404 idempotent Delete
	delErrs, err := store.DeleteBatch(ctx, []string{"docs/hello.txt", "docs/copy.txt", "docs/missing.txt"})
	require.NoError(t, err)
	assert.Empty(t, delErrs)

	_, err = store.Stat(ctx, "docs/hello.txt")
	assert.ErrorIs(t, err, ossfs.ErrNotFound)
}
