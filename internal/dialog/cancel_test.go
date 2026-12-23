package dialog

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/orpheus"
	api "github.com/orpheus-agents/orpheus/client"
)

func TestCancelPaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		want []string
	}{
		{"immediate", []string{"POST", "GET"}},
		{"known", []string{"POST", "GET"}},
		{"missing", []string{"GET", "GET"}},
		{"late", []string{"GET", "GET", "POST", "GET"}},
		{"finalizing", []string{"POST", "GET"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sid, rid, key := uuid.New(), uuid.New(), uuid.New()
			calls := make(chan string, 10)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls <- r.Method
				run := fmt.Sprintf("/api/v1/sessions/%s/runs/%s", sid, rid)
				switch r.URL.Path {
				case "/api/v1/runs":
					if r.Method != "GET" {
						t.Error("recreated cancelled request")
					}
					if tc.name == "late" && len(calls) > 1 {
						_, _ = fmt.Fprintf(w, `{"items":[{"id":"%s","session_id":"%s","input_fingerprint":"%s","status":"running"}],"next_cursor":null}`, rid, sid, key)
					} else {
						_, _ = fmt.Fprint(w, `{"items":[],"next_cursor":null}`)
					}
				case run + "/cancel":
					if tc.name == "immediate" {
						_, _ = fmt.Fprintf(w, `{"run_id":"%s","status":"cancelled"}`, rid)
						return
					}
					if tc.name == "finalizing" {
						w.WriteHeader(http.StatusConflict)
						_, _ = fmt.Fprint(w, `{"error":{"code":"run_not_cancellable"}}`)
					} else {
						_, _ = fmt.Fprintf(w, `{"run_id":"%s","status":"cancelling"}`, rid)
					}
				case run:
					_, _ = fmt.Fprintf(w, `{"id":"%s","session_id":"%s","status":"cancelled"}`, rid, sid)
				default:
					t.Error(r.URL)
				}
			}))
			defer srv.Close()
			client, err := orpheus.New(srv.URL, "test")
			if err != nil {
				t.Fatal(err)
			}
			c := &Cancellation{Operation: orpheus.Operation{ExternalKey: "prior", Key: key}}
			if tc.name == "immediate" || tc.name == "known" || tc.name == "finalizing" {
				c.Operation.SessionID, c.Operation.RunID = sid, rid
			}
			q, s, cat := queued(t)
			s.Cancel = c
			s.Session.Latest.ID = rid.String()
			s.Session.Latest.Status = "running"
			var result *api.Run
			for range 4 {
				prior := *c
				c, result, err = c.Advance(t.Context(), client, true)
				if err := s.finishCancellation(t.Context(), q, cat, prior, c, result); err != nil {
					t.Fatal(err)
				}
				if err != nil {
					t.Fatal(err)
				}
				if c == nil {
					break
				}
			}
			if tc.name != "missing" && (s.Active() || result == nil || result.Status != api.RunStatusCancelled) {
				t.Fatal(s.Session.Latest, result)
			}
			var got []string
			for len(calls) > 0 {
				got = append(got, <-calls)
			}
			if c != nil || !slices.Equal(got, tc.want) {
				t.Fatal(got)
			}
		})
	}
}
