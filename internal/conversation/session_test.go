package conversation

import (
	"errors"
	"testing"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

func TestTarget(t *testing.T) {
	base := config.TagTarget{Profile: "default", SandboxTemplate: "linux"}
	fast := config.TagTarget{Profile: "quick", SandboxTemplate: "linux"}
	deep := config.TagTarget{Profile: "quick", SandboxTemplate: "large"}
	w := config.Workflow{Profile: base.Profile, SandboxTemplate: base.SandboxTemplate, ProfileByTag: map[string]config.TagTarget{
		"fast": {Profile: "quick"}, "alias": fast, "deep": deep,
	}}
	var none config.TagTarget
	for _, tc := range []struct {
		pinned config.TagTarget
		tags   []string
		want   config.TagTarget
		err    error
	}{
		{none, nil, base, nil},
		{none, []string{"other"}, base, nil},
		{none, []string{"FAST", "alias"}, fast, nil},
		{none, []string{"deep"}, deep, nil},
		{none, []string{"fast", "deep"}, none, ErrConflictingTags},
		{base, []string{"deep"}, base, nil},
		{fast, []string{"deep", "fast"}, fast, nil},
		{config.TagTarget{Profile: "deleted", SandboxTemplate: "linux"}, nil, none, ErrProfileRemoved},
	} {
		got, err := Target(w, tc.pinned, tc.tags)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("pinned=%v tags=%v: got %v, %v", tc.pinned, tc.tags, got, err)
		}
	}
}

func TestNext(t *testing.T) {
	if (Session{}).Next("v1", false) != CreateSession {
		t.Fatal("missing initial session")
	}
	active := Session{ID: "s", Revision: "v1", SandboxState: "ready", AllowMultipleRuns: true, MaxTokens: 10, Latest: Run{ID: "r", Status: "running"}}
	for _, tc := range []struct {
		status           string
		current, changed Operation
	}{
		{"accepted", Wait, Wait}, {"starting", Wait, Wait}, {"running", Clarify, Wait}, {"cancelling", Wait, Wait}, {"finalizing", Wait, Wait},
		{"completed", CreateRun, CreateSession}, {"failed", CreateRun, CreateSession}, {"cancelled", CreateRun, CreateSession}, {"", Wait, Wait},
	} {
		s := active
		s.Latest.Status = tc.status
		if got := s.Next("v1", false); got != tc.current {
			t.Errorf("%s: got %v", tc.status, got)
		}
		if got := s.Next("v2", false); got != tc.changed {
			t.Errorf("changed %s: got %v", tc.status, got)
		}
	}
	if active.Next("v1", true) != Wait {
		t.Fatal("file bypassed preparation")
	}
	for _, change := range []func(*Session){
		func(s *Session) { s.TotalTokens = 10 },
		func(s *Session) { s.AllowMultipleRuns = false },
		func(s *Session) { s.SandboxState = "deleted" },
		func(s *Session) { s.SandboxState = "deleting" },
		func(s *Session) { s.SandboxState = "unavailable" },
		func(s *Session) { s.Latest.ErrorCode = "context_lost" },
		func(s *Session) { s.Latest.ErrorCode = "sandbox_lost" },
		func(s *Session) { s.Latest.StopReason = "token_limit" },
	} {
		s := active
		s.Latest.Status = "completed"
		change(&s)
		if s.Next("v1", false) != CreateSession {
			t.Errorf("reused %+v", s)
		}
	}
}

func TestClarificationTransfer(t *testing.T) {
	run := Run{ID: "run", Status: "completed"}
	c := Clarification{RunID: "run", MessageID: "input", Delivery: "rejected", ErrorCode: "run_finished_before_delivery"}
	if !c.CanTransfer(run) {
		t.Fatal("missed undelivered clarification")
	}
	for _, r := range []Run{
		{ID: "other", Status: "completed"}, {ID: "run", Status: "running"}, {ID: "run", Status: "cancelled"}, {ID: "run", Status: "failed"},
		{ID: "run", Status: "completed", StopReason: "user_request"}, {ID: "run", Status: "completed", StopReason: "token_limit"},
	} {
		if c.CanTransfer(r) {
			t.Errorf("transfer after %+v", r)
		}
	}
	for _, delivery := range []string{"pending", "sending", "uncertain", "delivered"} {
		other := c
		other.Delivery = delivery
		if other.CanTransfer(run) {
			t.Errorf("transfer after %s", delivery)
		}
	}
	for _, change := range []func(*Clarification){
		func(v *Clarification) { v.Transferred = true },
		func(v *Clarification) { v.Withdrawn = true },
		func(v *Clarification) { v.ErrorCode = "other" },
		func(v *Clarification) { v.MessageID = "" },
	} {
		other := c
		change(&other)
		if other.CanTransfer(run) {
			t.Errorf("unexpected transfer of %+v", other)
		}
	}
}
