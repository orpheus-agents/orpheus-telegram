// Package conversation decides how a Telegram dialog continues in Orpheus.
package conversation

import (
	"cmp"
	"errors"
	"strings"

	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

var (
	ErrConflictingTags = errors.New("conflicting profile tags")
	ErrProfileRemoved  = errors.New("pinned profile or template no longer available")
)

// Target resolves tags from the opening request only. Persist the resolved
// pair on acceptance, including an inherited template.
func Target(w config.Workflow, pinned config.TagTarget, tags []string) (config.TagTarget, error) {
	fallback := config.TagTarget{Profile: w.Profile, SandboxTemplate: w.SandboxTemplate}
	if pinned.Profile != "" {
		if pinned == fallback {
			return pinned, nil
		}
		for _, candidate := range w.ProfileByTag {
			candidate.SandboxTemplate = cmp.Or(candidate.SandboxTemplate, w.SandboxTemplate)
			if candidate == pinned {
				return pinned, nil
			}
		}
		return config.TagTarget{}, ErrProfileRemoved
	}
	var selected config.TagTarget
	for _, tag := range tags {
		candidate, ok := w.ProfileByTag[strings.ToLower(tag)]
		if !ok {
			continue
		}
		candidate.SandboxTemplate = cmp.Or(candidate.SandboxTemplate, w.SandboxTemplate)
		if selected.Profile != "" && candidate != selected {
			return config.TagTarget{}, ErrConflictingTags
		}
		selected = candidate
	}
	return cmp.Or(selected, fallback), nil
}

type Session struct {
	ID                     string
	Revision               string
	AllowMultipleRuns      bool
	SandboxState           string
	TotalTokens, MaxTokens int64
	Latest                 Run
}

type Run struct {
	ID         string
	Status     string
	StopReason string
	ErrorCode  string
}

type Operation int

const (
	Wait Operation = iota
	CreateSession
	CreateRun
	Clarify
)

// Next uses the last observed state. A dialog with unresolved cancellation
// or submission must reconcile that operation before calling Next.
func (s Session) Next(revision string, waitingForFiles bool) Operation {
	if s.ID == "" {
		return CreateSession
	}
	available := s.Revision == revision && s.TotalTokens < s.MaxTokens
	switch s.SandboxState {
	case "deleting", "deleted", "unavailable":
		available = false
	}
	switch s.Latest.Status {
	case "running":
		if available && !waitingForFiles && s.Latest.StopReason == "" {
			return Clarify
		}
	case "completed", "failed", "cancelled":
		if !available || !s.AllowMultipleRuns || s.Latest.StopReason == "token_limit" || s.Latest.ErrorCode == "sandbox_lost" || s.Latest.ErrorCode == "context_lost" {
			return CreateSession
		}
		return CreateRun
	}
	return Wait
}

// Clarification tracks the accepted message separately from the input cursor.
// The caller records the successor and the new operation in one transaction.
type Clarification struct {
	RunID       string
	MessageID   string
	Delivery    string
	ErrorCode   string
	Withdrawn   bool
	Transferred bool
}

func (c Clarification) CanTransfer(run Run) bool {
	return c.MessageID != "" && c.RunID != "" && c.RunID == run.ID && !c.Withdrawn && !c.Transferred &&
		c.Delivery == "rejected" && c.ErrorCode == "run_finished_before_delivery" &&
		run.Status == "completed" && run.StopReason == ""
}
