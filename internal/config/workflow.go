package config

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

type Voice struct {
	Mode              string        `yaml:"mode"`
	MaxDuration       time.Duration `yaml:"max_duration"`
	ShowTranscription bool          `yaml:"show_transcription"`
}

func (v Voice) Enabled() bool { return v.Mode != "" && v.Mode != "disabled" }

type Workflow struct {
	Voice    Voice  `yaml:"voice"`
	ID       string `yaml:"id"`
	Telegram struct {
		BotID    *int64 `yaml:"bot_id"`
		TokenEnv string `yaml:"token_env"`
	} `yaml:"telegram"`
	DirectMessages       bool          `yaml:"direct_messages"`
	AllowedUserIDs       []int64       `yaml:"allowed_user_ids"`
	AllowedChatIDs       []int64       `yaml:"allowed_chat_ids"`
	AllowedTopics        []Topic       `yaml:"allowed_topics"`
	ContextBotIDs        []int64       `yaml:"context_bot_ids"`
	TriggerBotIDs        []int64       `yaml:"trigger_bot_ids"`
	StartOnMention       bool          `yaml:"start_on_mention"`
	TriggerNames         []string      `yaml:"trigger_names"`
	TriggerNameRegex     string        `yaml:"trigger_name_regex"`
	MessageBatchWindow   time.Duration `yaml:"message_batch_window"`
	InitialContextTokens int           `yaml:"initial_context_token_budget"`
	RequestReactions     bool          `yaml:"request_reactions"`
	SendCommentary       bool          `yaml:"send_commentary_messages"`
	MaxConcurrentRuns    int           `yaml:"max_concurrent_runs"`
	Draining             bool          `yaml:"draining"`
	SessionSettings      `yaml:",inline"`
}

// SessionSettings contains the workflow inputs that determine session reuse.
type SessionSettings struct {
	Revision           string               `yaml:"revision"`
	Profile            string               `yaml:"profile"`
	SandboxTemplate    string               `yaml:"sandbox_template"`
	ProfileByTag       map[string]TagTarget `yaml:"profile_by_tag"`
	EnvFrom            []string             `yaml:"env_from"`
	Services           []string             `yaml:"services"`
	RunTimeoutSeconds  int                  `yaml:"run_timeout_seconds"`
	HookTimeoutSeconds int                  `yaml:"hook_timeout_seconds"`
	MaxSessionTokens   int64                `yaml:"max_session_tokens"`
	Files              Files                `yaml:"files"`
	Instructions       string               `yaml:"-"`
}

type TagTarget struct {
	Profile         string `yaml:"profile"`
	SandboxTemplate string `yaml:"sandbox_template"`
}

type Files struct {
	Service       string `yaml:"service"`
	MaxFileBytes  int64  `yaml:"max_file_bytes"`
	MaxImageBytes int64  `yaml:"max_image_bytes"`
	MaxBatchBytes int64  `yaml:"max_batch_bytes"`
}

func (s SessionSettings) EffectiveRevision(beforeRun string) (string, error) {
	s.Services = slices.Clone(s.Services)
	s.EnvFrom = slices.Clone(s.EnvFrom)
	slices.Sort(s.Services)
	slices.Sort(s.EnvFrom)
	data, err := json.Marshal(struct {
		SessionSettings
		BeforeRun string
	}{s, beforeRun}, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// LoadWorkflows reads a complete candidate configuration before activation.
// Bot identity and cross-workflow routes are checked separately by NewRoutes.
func LoadWorkflows(dir string) ([]Workflow, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var workflows []Workflow
	seen := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "#") || !strings.EqualFold(filepath.Ext(name), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		w, err := parseWorkflow(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if seen[w.ID] {
			return nil, fmt.Errorf("%s: duplicate workflow ID %q", name, w.ID)
		}
		seen[w.ID] = true
		workflows = append(workflows, w)
	}
	if len(workflows) == 0 {
		return nil, errors.New("at least one Markdown workflow is required")
	}
	return workflows, nil
}

func parseWorkflow(raw []byte) (Workflow, error) {
	var empty Workflow
	if !utf8.Valid(raw) {
		return empty, errors.New("workflow must be UTF-8")
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	header, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return empty, errors.New("missing YAML front matter")
	}
	front, body, ok := strings.Cut(header+"\n", "\n---\n")
	if !ok {
		return empty, errors.New("unclosed YAML front matter")
	}
	w := Workflow{
		Voice:          Voice{Mode: "disabled", MaxDuration: 10 * time.Minute},
		StartOnMention: true, SendCommentary: true, MaxConcurrentRuns: 10, InitialContextTokens: 100000,
		RunTimeoutSeconds: 3600, HookTimeoutSeconds: 120, MaxSessionTokens: 100000000,
		Files: Files{Service: "telegram", MaxFileBytes: 10 << 20, MaxImageBytes: 20 << 20, MaxBatchBytes: 100 << 20},
	}
	// Reject nulls (including empty allowlists written as a bare key) and
	// floats before the decoder can silently drop or truncate permissions.
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(front), &node); err != nil || !validValues(&node) {
		return empty, errors.New("invalid YAML values in workflow")
	}
	decoder := yaml.NewDecoder(strings.NewReader(front))
	decoder.KnownFields(true)
	if err := decoder.Decode(&w); err != nil || !errors.Is(decoder.Decode(&node), io.EOF) {
		return empty, errors.New("expected one YAML document with known fields and valid types")
	}
	w.Instructions = strings.TrimSpace(body)
	if err := w.validate(); err != nil {
		return empty, err
	}
	return w, nil
}

func validValues(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 {
		return false
	}
	switch n.ShortTag() {
	case "!!int":
		// YAML also accepts octal and hex. Telegram IDs are decimal.
		return decimal.MatchString(n.Value)
	case "!!float", "!!null", "!!merge":
		return false
	}
	for i, c := range n.Content {
		// Avoid converting booleans and numbers to names or patterns.
		if n.Kind == yaml.MappingNode && i%2 == 1 {
			switch n.Content[i-1].Value {
			case "profile", "sandbox_template", "token_env", "service", "trigger_name_regex":
				if c.Kind == yaml.ScalarNode && c.ShortTag() != "!!str" {
					return false
				}
			case "trigger_names", "services", "env_from":
				if c.Kind == yaml.SequenceNode {
					for _, item := range c.Content {
						if item.ShortTag() != "!!str" {
							return false
						}
					}
				}
			}
		}
		if !validValues(c) {
			return false
		}
	}
	return true
}

var (
	decimal     = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	workflowID  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,79}$`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	serviceCode = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	tagName     = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
)

func validNames(names []string, pattern *regexp.Regexp) bool {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !pattern.MatchString(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func (w Workflow) validate() error {
	if !workflowID.MatchString(w.ID) || strings.TrimSpace(w.Revision) == "" || strings.TrimSpace(w.Profile) == "" || strings.TrimSpace(w.SandboxTemplate) == "" {
		return errors.New("invalid workflow id, revision, profile or sandbox_template")
	}
	if id := w.Telegram.BotID; id != nil && *id <= 0 {
		return errors.New("telegram.bot_id must be positive")
	}
	if !envName.MatchString(w.Telegram.TokenEnv) {
		return errors.New("telegram.token_env must name an environment variable")
	}
	if !validNames(w.EnvFrom, envName) || !validNames(w.Services, serviceCode) {
		return errors.New("invalid or duplicate env_from or services entry")
	}
	if w.MessageBatchWindow < 0 || w.MaxConcurrentRuns < 1 || w.InitialContextTokens < 64 || w.RunTimeoutSeconds < 1 || w.HookTimeoutSeconds < 1 || w.MaxSessionTokens < 1 {
		return errors.New("invalid workflow limits")
	}
	switch w.Voice.Mode {
	case "disabled", "addressed", "all":
	case "allowed":
		if len(w.AllowedUserIDs) == 0 && (len(w.AllowedChatIDs) > 0 || len(w.AllowedTopics) > 0) {
			return errors.New("voice.mode allowed requires allowed_user_ids in groups")
		}
	default:
		return errors.New("invalid voice.mode")
	}
	if w.Voice.MaxDuration <= 0 {
		return errors.New("voice.max_duration must be positive")
	}
	f := w.Files
	if slices.Contains(w.Services, f.Service) {
		return errors.New("files.service is reserved for hooks")
	}
	if !serviceCode.MatchString(f.Service) || f.MaxFileBytes < 1 || f.MaxImageBytes < 1 || f.MaxBatchBytes < 1 || f.MaxBatchBytes > 100<<20 {
		return errors.New("invalid file service or limits")
	}
	for tag, target := range w.ProfileByTag {
		if !tagName.MatchString(tag) || strings.TrimSpace(target.Profile) == "" || target.SandboxTemplate != "" && strings.TrimSpace(target.SandboxTemplate) == "" {
			return errors.New("invalid profile_by_tag mapping")
		}
	}
	for _, name := range w.TriggerNames {
		if name == "" || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\r\n\u0085\u2028\u2029") {
			return errors.New("invalid trigger name")
		}
	}
	if w.TriggerNameRegex != "" {
		re, err := regexp.Compile(w.TriggerNameRegex)
		if err != nil || re.MatchString("") {
			return errors.New("invalid trigger_name_regex or empty match")
		}
	}
	return nil
}
