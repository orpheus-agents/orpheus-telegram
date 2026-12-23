package orpheus

import (
	"encoding/json/v2"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	api "github.com/orpheus-agents/orpheus/client"
)

// Operation is the durable part of one admission. An absent session ID
// creates a session. An absent run ID in a known session starts a run.
type Operation struct {
	Key              uuid.UUID
	Namespace        string
	ExternalKey      string
	SessionID, RunID uuid.UUID
	Body             []byte
}

type Input struct {
	Namespace        string
	ExternalKey      string
	SessionID, RunID uuid.UUID
	Target           config.TagTarget
	Messages         []string
	BeforeRun        string
	FileManifest     string
}

// Prepare serializes one admission before the first network attempt.
// Input contains a file manifest without credentials. Orpheus supplies
// the Telegram service to the hook on every run, even for text-only input.
func Prepare(w config.Workflow, in Input, limit int) (Operation, error) {
	if slices.Contains(w.Services, w.Files.Service) {
		return Operation{}, errors.New("files.service is reserved for hooks")
	}
	if in.ExternalKey == "" || len(in.Messages) == 0 || len(in.Messages) > 256 {
		return Operation{}, errors.New("invalid admission input")
	}
	op := Operation{Key: uuid.New(), Namespace: in.Namespace, ExternalKey: in.ExternalKey, SessionID: in.SessionID, RunID: in.RunID}
	messages := make([]api.TextMessage, len(in.Messages))
	for i, text := range in.Messages {
		if text == "" {
			return Operation{}, errors.New("empty admission message")
		}
		messages[i].Text = text
	}
	fingerprint := op.Key.String()
	services := []string{w.Files.Service}
	env := map[string]string{"ORPHEUS_TELEGRAM_REQUEST": in.FileManifest}
	var req any
	switch {
	case in.RunID != uuid.Nil:
		if in.SessionID == uuid.Nil || len(messages) != 1 {
			return Operation{}, errors.New("clarifications require a session and one message")
		}
		messages[0].ExternalKey = &fingerprint
		req = api.SendMessage{Messages: messages}
	case w.Files.Service == "" || in.FileManifest == "":
		return Operation{}, errors.New("missing file service or manifest")
	case in.SessionID != uuid.Nil:
		req = api.CreateRun{Messages: messages, Services: &services, Env: &env, InputFingerprint: &fingerprint}
	default:
		if in.BeforeRun == "" || in.Target.Profile == "" || in.Target.SandboxTemplate == "" {
			return Operation{}, errors.New("missing session configuration")
		}
		sandbox := api.SandboxInput{Template: in.Target.SandboxTemplate}
		if len(w.EnvFrom) > 0 {
			sandbox.EnvFrom = &w.EnvFrom
		}
		if len(w.Services) > 0 {
			sandbox.Services = &w.Services
		}
		op.Namespace = "telegram/" + w.ID
		req = api.CreateSession{
			Namespace: &op.Namespace, ExternalKey: &in.ExternalKey, AllowMultipleRuns: new(true),
			InputFingerprint: &fingerprint, Messages: messages, Services: &services, Env: &env,
			Configuration: api.ConfigurationInput{
				Agent:   api.AgentInput{Profile: in.Target.Profile, Instructions: &w.Instructions},
				Sandbox: sandbox,
				Hooks:   &api.HooksInput{BeforeRun: &in.BeforeRun, TimeoutSeconds: &w.HookTimeoutSeconds},
				Limits:  &api.LimitsInput{RunTimeoutSeconds: &w.RunTimeoutSeconds, MaxSessionTokens: &w.MaxSessionTokens},
			},
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Operation{}, err
	}
	if len(body) > limit {
		return Operation{}, &Error{Status: 413, Code: "request_too_large"}
	}
	op.Body = body
	return op, nil
}
