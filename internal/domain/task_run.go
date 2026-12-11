// Package domain contains Lassie's core concepts and lifecycle rules.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// ErrInvalidTransition identifies a lifecycle change that is not allowed.
var ErrInvalidTransition = errors.New("invalid state transition")

type RunStatus string

const (
	RunQueued         RunStatus = "queued"
	RunRunning        RunStatus = "running"
	RunWaitingForUser RunStatus = "waiting_for_user"
	RunSucceeded      RunStatus = "succeeded"
	RunFailed         RunStatus = "failed"
	RunCancelled      RunStatus = "cancelled"
)

type StepStatus string

const (
	StepPending        StepStatus = "pending"
	StepRunning        StepStatus = "running"
	StepWaitingForUser StepStatus = "waiting_for_user"
	StepSucceeded      StepStatus = "succeeded"
	StepFailed         StepStatus = "failed"
	StepCancelled      StepStatus = "cancelled"
)

type ExecutionStatus string

const (
	ExecutionPending        ExecutionStatus = "pending"
	ExecutionRunning        ExecutionStatus = "running"
	ExecutionWaitingForUser ExecutionStatus = "waiting_for_user"
	ExecutionSucceeded      ExecutionStatus = "succeeded"
	ExecutionFailed         ExecutionStatus = "failed"
	ExecutionCancelled      ExecutionStatus = "cancelled"
)

type Task struct {
	ID        string
	Title     string
	Slug      string
	Input     string
	CreatedAt time.Time
}

const (
	maxTaskTitleRunes = 60
	maxTaskSlugBytes  = 40
)

// DeriveTaskTitle extracts a short human-readable title from a task input by
// taking the first non-empty line or clause before a colon or period,
// collapsing whitespace, and truncating at a word boundary to at most 60
// characters (with '…' if truncated).
func DeriveTaskTitle(input string) string {
	var firstLine string
	for _, line := range strings.Split(input, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			firstLine = trimmed
			break
		}
	}
	if firstLine == "" {
		return ""
	}

	clause := firstLineClause(firstLine)
	collapsed := strings.Join(strings.Fields(clause), " ")
	if collapsed == "" {
		collapsed = strings.Join(strings.Fields(firstLine), " ")
	}
	return truncateAtWordBoundary(collapsed, maxTaskTitleRunes)
}

func firstLineClause(line string) string {
	runes := []rune(line)
	for i, r := range runes {
		if r == ':' {
			if i > 0 {
				return string(runes[:i])
			}
			continue
		}
		if r == '.' {
			prevIsAlnumOrDot := i > 0 && (unicode.IsLetter(runes[i-1]) || unicode.IsDigit(runes[i-1]) || runes[i-1] == '_' || runes[i-1] == '.')
			nextIsAlnum := i+1 < len(runes) && (unicode.IsLetter(runes[i+1]) || unicode.IsDigit(runes[i+1]) || runes[i+1] == '_')
			if prevIsAlnumOrDot && nextIsAlnum {
				continue
			}
			if i > 0 {
				return string(runes[:i])
			}
		}
	}
	return line
}

func truncateAtWordBoundary(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	limit := maxRunes - 1
	if limit <= 0 {
		return "…"
	}
	cut := limit
	if !unicode.IsSpace(runes[limit]) {
		lastSpace := -1
		for i := limit - 1; i >= 0; i-- {
			if unicode.IsSpace(runes[i]) {
				lastSpace = i
				break
			}
		}
		if lastSpace > 0 {
			cut = lastSpace
		}
	}
	prefix := strings.TrimRightFunc(string(runes[:cut]), func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == ';' || r == ':' || r == '-'
	})
	if prefix == "" {
		prefix = string(runes[:limit])
	}
	return prefix + "…"
}

// DeriveTaskSlug converts a title into a lowercase kebab-case identifier
// ([a-z0-9-], consecutive hyphens collapsed, leading and trailing hyphens
// trimmed, at most 40 characters).
func DeriveTaskSlug(title string) string {
	var b strings.Builder
	lastHyphen := true
	for _, r := range strings.ToLower(title) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastHyphen = false
		default:
			if !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) <= maxTaskSlugBytes {
		return slug
	}
	truncated := slug[:maxTaskSlugBytes]
	if slug[maxTaskSlugBytes] != '-' {
		if idx := strings.LastIndexByte(truncated, '-'); idx > 0 {
			truncated = truncated[:idx]
		}
	}
	return strings.Trim(truncated, "-")
}

type TaskRun struct {
	ID         string
	Task       Task
	Project    string
	BaseCommit string
	// Source is an opaque string the submitter attaches to the run (for
	// example where the request came from). Lassie stores and returns it but
	// never interprets it. Empty means no source.
	Source string
	// Metadata carries tool-agnostic execution facts the executor writes
	// while the run is in flight, such as session identifiers. Keys belong to
	// the executor, never to the schema.
	Metadata    map[string]string
	Workflow    WorkflowSnapshot
	Status      RunStatus
	CurrentStep int
	Steps       []StepRun
	CreatedAt   time.Time
	CompletedAt *time.Time
}

type StepRun struct {
	ID            string
	RunID         string
	StepID        string
	Status        StepStatus
	Attempts      int
	ResultSummary string
	Error         string
}

type Execution struct {
	ID        string
	StepRunID string
	Status    ExecutionStatus
}

// IsFinal reports whether the run has reached a settled terminal state.
func (s RunStatus) IsFinal() bool {
	switch s {
	case RunSucceeded, RunFailed, RunCancelled:
		return true
	default:
		return false
	}
}

// TransitionTo changes the run status when the lifecycle allows the change.
func (r *TaskRun) TransitionTo(next RunStatus) error {
	if !validRunTransition(r.Status, next) {
		return transitionError("run", string(r.Status), string(next))
	}
	r.Status = next
	return nil
}

// TransitionTo changes the step status when the lifecycle allows the change.
func (s *StepRun) TransitionTo(next StepStatus) error {
	if !validStepTransition(s.Status, next) {
		return transitionError("step", string(s.Status), string(next))
	}
	s.Status = next
	return nil
}

// TransitionTo changes the execution status when the lifecycle allows the change.
func (e *Execution) TransitionTo(next ExecutionStatus) error {
	if !validExecutionTransition(e.Status, next) {
		return transitionError("execution", string(e.Status), string(next))
	}
	e.Status = next
	return nil
}

func validRunTransition(from, to RunStatus) bool {
	switch from {
	case RunQueued:
		return to == RunRunning || to == RunCancelled
	case RunRunning:
		return to == RunWaitingForUser || to == RunSucceeded || to == RunFailed || to == RunCancelled
	case RunWaitingForUser:
		return to == RunRunning || to == RunFailed || to == RunCancelled
	default:
		return false
	}
}

func validStepTransition(from, to StepStatus) bool {
	switch from {
	case StepPending:
		return to == StepRunning || to == StepCancelled
	case StepRunning:
		return to == StepPending || to == StepWaitingForUser || to == StepSucceeded || to == StepFailed || to == StepCancelled
	case StepWaitingForUser:
		return to == StepRunning || to == StepFailed || to == StepCancelled
	case StepSucceeded, StepFailed:
		return to == StepPending
	default:
		return false
	}
}

func validExecutionTransition(from, to ExecutionStatus) bool {
	switch from {
	case ExecutionPending:
		return to == ExecutionRunning || to == ExecutionCancelled
	case ExecutionRunning:
		return to == ExecutionWaitingForUser || to == ExecutionSucceeded || to == ExecutionFailed || to == ExecutionCancelled
	case ExecutionWaitingForUser:
		return to == ExecutionRunning || to == ExecutionSucceeded || to == ExecutionFailed || to == ExecutionCancelled
	default:
		return false
	}
}

func transitionError(entity, from, to string) error {
	return fmt.Errorf("%w: %s cannot change from %q to %q", ErrInvalidTransition, entity, from, to)
}
