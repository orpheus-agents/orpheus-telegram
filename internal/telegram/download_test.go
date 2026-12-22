package telegram

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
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
