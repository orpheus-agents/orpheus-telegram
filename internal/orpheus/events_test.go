package orpheus

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestWatch(t *testing.T) {
	sid, rid, mid := uuid.New(), uuid.New(), uuid.New()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") != "7" || r.Header.Get("Authorization") != "Bearer token" {
			t.Error("wrong cursor or credentials")
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = fmt.Fprintf(w, `: keep-alive

id: 8
event: run.updated
data: {"session_id":"%[1]s","id":"8","type":"run.updated","data":{"id":"%[2]s","session_id":"%[1]s","status":"running"}}

id: 9
data: {"session_id":"%[1]s","id":"9","type":"message.updated",
data: "data":{"id":"%[3]s","session_id":"%[1]s","run_id":"%[2]s","role":"assistant","text":"ok"}}

id: 10
data: {"session_id":"%[1]s","id":"10","type":"sandbox.updated","data":{"state":"paused"}}

id: 11
data: {"session_id":"%[1]s","id":"11","type":"tool_call.updated","data":{}}

id: 12
data: {"id":"12"`, sid, rid, mid)
	})
	var seen []string
	err := c.Watch(t.Context(), sid, "7", func(e Event) error {
		seen = append(seen, e.ID)
		switch e.ID {
		case "8":
			if e.Run == nil || e.Run.ID != rid {
				t.Error(e)
			}
		case "9":
			if e.Message == nil || e.Message.ID != mid {
				t.Error(e)
			}
		case "10":
			if e.Sandbox == nil || e.Sandbox.State != "paused" {
				t.Error(e)
			}
		}
		return nil
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) || !slices.Equal(seen, []string{"8", "9", "10", "11"}) {
		t.Fatal(seen, err)
	}
	stop := errors.New("commit failed")
	if err := c.Watch(t.Context(), sid, "7", func(Event) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	for _, bad := range []string{"{}", fmt.Sprintf(`{"id":"12","session_id":"%s","type":"run.updated","data":{}}`, sid), fmt.Sprintf(`{"id":"12","session_id":"%s","type":"sandbox.updated","data":{"state":"paused"}}`, uuid.New())} {
		if _, err := parseEvent(sid, "12", []byte(bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestFindRun(t *testing.T) {
	op := Operation{Key: uuid.New(), ExternalKey: "test", SessionID: uuid.New()}
	item := fmt.Sprintf(`{"id":"%s","session_id":"%s","input_fingerprint":"%s","status":"running"}`, uuid.New(), op.SessionID, op.Key)
	for _, tc := range []struct {
		body        string
		found, fail bool
	}{
		{`{"items":[]}`, false, true},
		{`{"items":[],"next_cursor":null}`, false, false},
		{`{"items":[` + item + `]}`, false, true},
		{`{"items":[` + item + `],"next_cursor":null}`, true, false},
		{`{"items":[` + item + "," + item + `],"next_cursor":null}`, false, true},
		{`{"items":[` + item + `],"next_cursor":"more"}`, false, true},
		{`{"items":[{}],"next_cursor":null}`, false, true},
		{`{}`, false, true},
	} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if r.Method != "GET" || r.URL.Path != "/prefix/api/v1/sessions/"+op.SessionID.String()+"/runs" || q.Has("namespace") || q.Has("external_key") || q.Get("input_fingerprint") != op.Key.String() {
				t.Error(r.URL)
			}
			_, _ = io.WriteString(w, tc.body)
		})
		run, err := c.FindRun(t.Context(), op)
		if (run != nil) != tc.found || (err != nil) != tc.fail {
			t.Fatal(tc.body, run, err)
		}
	}
}

func TestInvalidStreamCursor(t *testing.T) {
	sid := uuid.New()
	for _, id := range []string{"bad", "-1", "+1", "9223372036854775808", "00000000000000000000"} {
		c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, `id: %s
data: {"session_id":"%s","id":"%s","type":"sandbox.updated","data":{"state":"paused"}}

`, id, sid, id)
		})
		if err := c.Watch(t.Context(), sid, "7", func(Event) error { t.Error("applied invalid ID", id); return nil }); err == nil {
			t.Fatal(id)
		}
	}
}

func TestFindRunInWorkflowNamespace(t *testing.T) {
	op := Operation{Key: uuid.New(), ExternalKey: "9/ops/-1/0/1", Namespace: new("telegram/ops")}
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/prefix/api/v1/runs" || q.Get("namespace") != "telegram/ops" || q.Get("external_key") != op.ExternalKey || q.Get("input_fingerprint") != op.Key.String() {
			t.Error(r.URL)
		}
		_, _ = io.WriteString(w, `{"items":[],"next_cursor":null}`)
	})
	if r, err := c.FindRun(t.Context(), op); err != nil || r != nil {
		t.Fatal(r, err)
	}
}

func TestFindRunMissingSession(t *testing.T) {
	op := Operation{Key: uuid.New(), SessionID: uuid.New(), ExternalKey: "test"}
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"code":"session_not_found"}}`)
	})
	if r, err := c.FindRun(t.Context(), op); err != nil || r != nil {
		t.Fatal(r, err)
	}
}
