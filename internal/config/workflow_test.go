package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const base = `---
id: ops
revision: "1"
profile: default
sandbox_template: linux
telegram:
  token_env: OPS_TOKEN
`

func workflow(t *testing.T, fields string) Workflow {
	t.Helper()
	w, err := parseWorkflow([]byte(base + fields + "\n---\n\nCheck incidents.\n"))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWorkflowDefaults(t *testing.T) {
	w := workflow(t, "")
	if w.ID != "ops" || w.Telegram.TokenEnv != "OPS_TOKEN" || w.Instructions != "Check incidents." || w.DirectMessages || !w.StartOnMention || w.RequestReactions || !w.SendCommentary || w.Draining || w.MessageBatchWindow != 0 {
		t.Fatalf("unexpected workflow: %+v", w)
	}
	if w.Files != (Files{"telegram", 10 << 20, 20 << 20, 100 << 20}) || w.RunTimeoutSeconds != 3600 || w.HookTimeoutSeconds != 120 || w.MaxConcurrentRuns != 10 || w.InitialContextTokens != 100000 || w.MaxSessionTokens != 100000000 {
		t.Fatalf("unexpected limits: %+v", w)
	}
}

func TestExplicitFileServiceAccess(t *testing.T) {
	for _, fields := range []string{"services: [telegram]", "services: [other]\nfiles: {service: other}"} {
		w := workflow(t, fields)
		if len(w.Services) != 1 || w.Services[0] != w.Files.Service {
			t.Fatalf("unexpected services: %v, file service: %q", w.Services, w.Files.Service)
		}
	}
}

func TestWorkflowOverrides(t *testing.T) {
	w := workflow(t, `allowed_chat_ids: [-1001234567890]
allowed_topics: [{chat_id: -1001234567890, topic_id: 42}]
direct_messages: true
allowed_user_ids: [5555555555]
trigger_bot_ids: [42]
start_on_mention: false
send_commentary_messages: false
request_reactions: true
message_batch_window: 250ms
profile_by_tag:
  fast: {profile: quick, sandbox_template: small}
trigger_names: [Орфей]
trigger_name_regex: 'ops-[0-9]+'
files: {service: custom}
`)
	if !w.RequestReactions || w.StartOnMention || w.SendCommentary || w.MessageBatchWindow != 250*time.Millisecond || w.Files.Service != "custom" || w.Files.MaxFileBytes != 10<<20 || w.ProfileByTag["fast"] != (TagTarget{"quick", "small"}) {
		t.Fatalf("unexpected workflow: %+v", w)
	}
	r, err := NewRoutes(9, []Workflow{w})
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := r.Resolve("supergroup", Topic{-1001234567890, 42}, Sender{ID: 5555555555}); id != "ops" || !ok {
		t.Fatal("expected user access")
	}
}

func TestInvalidWorkflows(t *testing.T) {
	for _, fields := range []string{
		"telegram: {token_env: SECRET}", "unknown: SECRET", "allowed_user_ids:", "allowed_user_ids: [1.5]", "allowed_user_ids: [012]",
		"allowed_user_ids: [!!int 013]", "allowed_user_ids: [null]", "allowed_chat_ids: [oops]", "allowed_topics: [{chat: -1}]",
		"env_from: [A,A]", "services: [Wrong]", "services: [telegram, telegram]", "files: {service: Wrong}", "max_concurrent_runs: 0", "message_batch_window: -1s",
		"profile_by_tag: {fast: {profile: 1}}", "trigger_name_regex: true", "trigger_names: ['']", "trigger_name_regex: '['", "trigger_name_regex: 'a*'", "profile_by_tag: {fast: {}}",
		"profile_by_tag: {Fast: {profile: test}}", "files: {max_batch_bytes: -1}", "files: {unknown: SECRET}",
		"files: &x {service: custom}\nmerge: *x", "<<: {draining: true}",
	} {
		if _, err := parseWorkflow([]byte(base + fields + "\n---")); err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("fields %q: %v", fields, err)
		}
	}
	for _, raw := range []string{"", base, "---\n---", strings.Replace(base, "OPS_TOKEN", "bad-name", 1) + "---", strings.Replace(base, "id: ops", "id: ' '", 1) + "---"} {
		if _, err := parseWorkflow([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestLoadWorkflows(t *testing.T) {
	dir := t.TempDir()
	write := func(name, raw string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".hidden.md", "invalid")
	write("notes.txt", "ignore")
	if _, err := LoadWorkflows(dir); err == nil {
		t.Fatal("empty directory")
	}
	write("z.MD", strings.ReplaceAll(base+"---\nfirst\n---\nlast", "\n", "\r\n"))
	write("a.md", strings.Replace(base, "id: ops", "id: other", 1)+"---")
	ws, err := LoadWorkflows(dir)
	if err != nil || len(ws) != 2 || ws[0].ID != "other" || ws[1].Instructions != "first\n---\nlast" {
		t.Fatalf("load: %+v, %v", ws, err)
	}
	for _, raw := range []string{base + "---", "invalid"} {
		write("b.md", raw)
		if ws, err := LoadWorkflows(dir); err == nil || ws != nil {
			t.Fatalf("partial load: %+v, %v", ws, err)
		}
	}
}

func TestEffectiveRevision(t *testing.T) {
	revision := func(w Workflow, hook string) string {
		t.Helper()
		rev, err := w.EffectiveRevision(hook)
		if err != nil {
			t.Fatal(err)
		}
		return rev
	}
	w := workflow(t, "services: [git, mail]\nenv_from: [BASE, URL]")
	want := revision(w, "hook")
	equivalent := workflow(t, "services: [mail, git]\nenv_from: [URL, BASE]\nallowed_user_ids: [42]\ndraining: true\nmessage_batch_window: 1s")
	if revision(equivalent, "hook") != want {
		t.Fatal("operational changes rotated the session")
	}
	if revision(w, "changed") == want {
		t.Fatal("hook ignored")
	}
	for _, change := range []func(*Workflow){
		func(v *Workflow) { v.Services = nil }, func(v *Workflow) { v.EnvFrom = nil }, func(v *Workflow) { v.Instructions = "changed" },
		func(v *Workflow) { v.Profile = "fast" }, func(v *Workflow) { v.SandboxTemplate = "other" }, func(v *Workflow) { v.Revision = "2" },
		func(v *Workflow) { v.ProfileByTag = map[string]TagTarget{"fast": {Profile: "quick"}} },
	} {
		other := w
		change(&other)
		if revision(other, "hook") == want {
			t.Errorf("did not rotate: %+v", other)
		}
	}
}

func TestWorkflowTextTypes(t *testing.T) {
	for _, field := range []string{"trigger_names: [true, 123]", "services: [true]", "env_from: [true]"} {
		if _, err := parseWorkflow([]byte(base + field + "\n---")); err == nil {
			t.Errorf("accepted %s", field)
		}
	}
	w := workflow(t, `trigger_names: ["true","123"]
services: ["true"]
env_from: ["true"]`)
	if w.TriggerNames[1] != "123" || w.Services[0] != "true" || w.EnvFrom[0] != "true" {
		t.Fatal(w)
	}
	tagged, err := parseWorkflow([]byte(strings.Replace(base, "profile: default", "profile: ! default", 1) + "---"))
	if err != nil || tagged.Profile != "default" {
		t.Fatal(tagged, err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.md"), []byte(base+"---\n\xff"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWorkflows(dir); err == nil || !strings.Contains(err.Error(), "bad.md") {
		t.Fatalf("invalid UTF-8: %v", err)
	}
}

func TestRevisionCanonicalizesWithoutMutation(t *testing.T) {
	s := SessionSettings{Services: []string{"mail", "git"}, EnvFrom: []string{"URL", "BASE"}}
	want, err := s.EffectiveRevision("hook")
	if err != nil {
		t.Fatal(err)
	}
	if s.Services[0] != "mail" || s.EnvFrom[0] != "URL" {
		t.Fatal("mutated caller settings")
	}
	for _, other := range []SessionSettings{
		{Services: []string{"git", "mail"}, EnvFrom: s.EnvFrom},
		{Services: s.Services, EnvFrom: []string{"BASE", "URL"}},
	} {
		got, err := other.EffectiveRevision("hook")
		if err != nil || got != want {
			t.Fatal("reordering changed revision", err)
		}
	}
}

func TestExpectedBot(t *testing.T) {
	for _, id := range []string{"0", "-1", "012", "3.4", "null"} {
		if _, err := parseWorkflow([]byte(base + "  bot_id: " + id + "\n---\nCheck incidents.")); err == nil {
			t.Error(id)
		}
	}
	if w := workflow(t, "  bot_id: 5555555555"); w.Telegram.BotID == nil || *w.Telegram.BotID != 5555555555 {
		t.Fatal(w.Telegram)
	}
}

func TestVoiceConfiguration(t *testing.T) {
	if got := workflow(t, "").Voice; got != (Voice{Mode: "disabled", MaxDuration: 10 * time.Minute}) || got.Enabled() {
		t.Fatal(got)
	}
	for _, mode := range []string{"allowed", "addressed", "all"} {
		w := workflow(t, "allowed_chat_ids: [-1]\nallowed_user_ids: [2]\nvoice: {mode: "+mode+", max_duration: 30s, show_transcription: true}")
		if !w.Voice.Enabled() || w.Voice.Mode != mode || !w.Voice.ShowTranscription || w.Voice.MaxDuration != 30*time.Second {
			t.Fatal(w.Voice)
		}
	}
	for _, fields := range []string{"voice: {mode: open}", "voice: {max_duration: -1s}", "voice: {api_key: SECRET}", "allowed_chat_ids: [-1]\nvoice: {mode: allowed}", "allowed_topics: [{chat_id: -1, topic_id: 1}]\nvoice: {mode: allowed}"} {
		if _, err := parseWorkflow([]byte(base + fields + "\n---\n")); err == nil {
			t.Fatal(fields)
		}
	}
}
