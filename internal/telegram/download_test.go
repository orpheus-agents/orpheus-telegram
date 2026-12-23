package telegram

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundedDownload(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getFile") {
			id := r.FormValue("file_id")
			if id == "" {
				var p struct {
					ID string `json:"file_id"`
				}
				if err := json.UnmarshalRead(r.Body, &p); err != nil {
					t.Error(err)
				}
				id = p.ID
			}
			if id == "declared" {
				t.Error("requested oversized file")
			}
			if id == "missing" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":400,"description":%q}`, r.URL.Path)
				return
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"file_id":%q,"file_path":"docs/%s"}}`, id, id)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/docs/good"):
			_, _ = fmt.Fprint(w, "data")
		case strings.HasSuffix(r.URL.Path, "/docs/unknown"):
			w.(http.Flusher).Flush()
			_, _ = fmt.Fprint(w, "12345")
		case strings.HasSuffix(r.URL.Path, "/docs/redirect"):
			http.Redirect(w, r, "/other", http.StatusFound)
		default:
			t.Error("unexpected download")
		}
	})
	for _, tc := range []struct {
		id   string
		size int64
		want error
	}{
		{"good", 4, nil}, {"good", 0, nil}, {"good", 3, ErrUnavailable}, {"unknown", 0, ErrTooLarge}, {"redirect", 0, ErrUnavailable}, {"declared", 5, ErrTooLarge}, {"../bad", 0, ErrUnavailable},
	} {
		got, err := c.Download(t.Context(), tc.id, tc.size, 4)
		if !errors.Is(err, tc.want) || err == nil && string(got) != "data" || err != nil && got != nil {
			t.Fatal(tc, err)
		}
	}
	if _, err := c.Download(t.Context(), "missing", 0, 10); err == nil || strings.Contains(err.Error(), "123:") {
		t.Fatal(err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type unreadableBody struct{}

func (unreadableBody) Read([]byte) (int, error) { panic("oversized body was read") }
func (unreadableBody) Close() error             { return nil }

func TestDownloadMetadata(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		declared, limit, reported int64
		requests, gets            int32
		want                      error
	}{
		{"ceiling", 21 << 20, 30 << 20, 0, 0, 0, ErrTooLarge},
		{"metadata", 0, 4, 5, 1, 0, ErrTooLarge},
		{"mismatch", 0, 4, 3, 1, 1, ErrUnavailable},
		{"length", 0, 4, 0, 1, 1, ErrTooLarge},
		{"unicode", 0, 4, 4, 1, 1, nil},
		{"empty", 0, 0, 0, 1, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests, gets atomic.Int32
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"file_path":"documents/file_0.данные","file_size":%d}}`, tc.reported)
			})
			c.http = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				gets.Add(1)
				if !strings.HasSuffix(r.URL.EscapedPath(), "/documents/"+url.PathEscape("file_0.данные")) {
					t.Error("wrong file path")
				}
				res := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("data")), ContentLength: 4}
				switch tc.name {
				case "length":
					res.Body = unreadableBody{}
					res.ContentLength = 5
				case "empty":
					res.Body = http.NoBody
					res.ContentLength = 0
				}
				return res, nil
			})}
			b, err := c.Download(t.Context(), "file", tc.declared, tc.limit)
			if !errors.Is(err, tc.want) || requests.Load() != tc.requests || gets.Load() != tc.gets || tc.name == "unicode" && string(b) != "data" {
				t.Fatal(err, requests.Load(), gets.Load())
			}
		})
	}
}

func TestDownloadHTTPTimeout(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getFile") {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"file_id":"file","file_path":"docs/a"}}`)
			return
		}
		<-r.Context().Done()
	})
	c.http.Timeout = 200 * time.Millisecond
	if _, err := c.Download(t.Context(), "file", 0, 10); !errors.Is(err, context.DeadlineExceeded) || t.Context().Err() != nil || strings.Contains(err.Error(), "123:") {
		t.Fatal(err)
	}
}
