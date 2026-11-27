// Package domain contains Collie's core concepts and lifecycle rules.
package domain

import (
	"errors"
	"fmt"
	"time"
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
	Input     string
	CreatedAt time.Time
}

type TaskRun struct {
	ID         string
	Task       Task
	Project    string
	BaseCommit string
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
