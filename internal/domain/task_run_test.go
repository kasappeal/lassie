package domain

import (
	"errors"
	"testing"
)

func TestTaskRunTransitionTo(t *testing.T) {
	tests := []struct {
		name    string
		from    RunStatus
		to      RunStatus
		wantErr bool
	}{
		{name: "start queued run", from: RunQueued, to: RunRunning},
		{name: "cancel queued run", from: RunQueued, to: RunCancelled},
		{name: "wait for user", from: RunRunning, to: RunWaitingForUser},
		{name: "succeed", from: RunRunning, to: RunSucceeded},
		{name: "fail", from: RunRunning, to: RunFailed},
		{name: "cancel running run", from: RunRunning, to: RunCancelled},
		{name: "resume after waiting", from: RunWaitingForUser, to: RunRunning},
		{name: "fail after waiting", from: RunWaitingForUser, to: RunFailed},
		{name: "cancel after waiting", from: RunWaitingForUser, to: RunCancelled},
		{name: "cannot restart succeeded run", from: RunSucceeded, to: RunRunning, wantErr: true},
		{name: "cannot wait before starting", from: RunQueued, to: RunWaitingForUser, wantErr: true},
		{name: "cannot repeat state", from: RunRunning, to: RunRunning, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := TaskRun{Status: tt.from}
			err := run.TransitionTo(tt.to)

			if tt.wantErr {
				if !errors.Is(err, ErrInvalidTransition) {
					t.Fatalf("TransitionTo() error = %v, want ErrInvalidTransition", err)
				}
				if run.Status != tt.from {
					t.Fatalf("status changed to %q after rejected transition", run.Status)
				}
				return
			}

			if err != nil {
				t.Fatalf("TransitionTo() unexpected error: %v", err)
			}
			if run.Status != tt.to {
				t.Fatalf("status = %q, want %q", run.Status, tt.to)
			}
		})
	}
}

func TestStepRunTransitionTo(t *testing.T) {
	tests := []struct {
		name    string
		from    StepStatus
		to      StepStatus
		wantErr bool
	}{
		{name: "start pending step", from: StepPending, to: StepRunning},
		{name: "wait for user", from: StepRunning, to: StepWaitingForUser},
		{name: "succeed", from: StepRunning, to: StepSucceeded},
		{name: "fail", from: StepRunning, to: StepFailed},
		{name: "resume after waiting", from: StepWaitingForUser, to: StepRunning},
		{name: "cancel after waiting", from: StepWaitingForUser, to: StepCancelled},
		{name: "rewind running step to pending", from: StepRunning, to: StepPending},
		{name: "rewind succeeded step to pending", from: StepSucceeded, to: StepPending},
		{name: "rewind failed step to pending", from: StepFailed, to: StepPending},
		{name: "cannot restart succeeded step directly to running", from: StepSucceeded, to: StepRunning, wantErr: true},
		{name: "cannot succeed before starting", from: StepPending, to: StepSucceeded, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			step := StepRun{Status: tt.from}
			err := step.TransitionTo(tt.to)

			if tt.wantErr {
				if !errors.Is(err, ErrInvalidTransition) {
					t.Fatalf("TransitionTo() error = %v, want ErrInvalidTransition", err)
				}
				if step.Status != tt.from {
					t.Fatalf("status changed to %q after rejected transition", step.Status)
				}
				return
			}

			if err != nil {
				t.Fatalf("TransitionTo() unexpected error: %v", err)
			}
			if step.Status != tt.to {
				t.Fatalf("status = %q, want %q", step.Status, tt.to)
			}
		})
	}
}

func TestExecutionTransitionTo(t *testing.T) {
	tests := []struct {
		name    string
		from    ExecutionStatus
		to      ExecutionStatus
		wantErr bool
	}{
		{name: "start pending execution", from: ExecutionPending, to: ExecutionRunning},
		{name: "wait for user", from: ExecutionRunning, to: ExecutionWaitingForUser},
		{name: "succeed", from: ExecutionRunning, to: ExecutionSucceeded},
		{name: "fail", from: ExecutionRunning, to: ExecutionFailed},
		{name: "resume after waiting", from: ExecutionWaitingForUser, to: ExecutionRunning},
		{name: "complete after user interaction", from: ExecutionWaitingForUser, to: ExecutionSucceeded},
		{name: "cancel after waiting", from: ExecutionWaitingForUser, to: ExecutionCancelled},
		{name: "cannot restart failed execution", from: ExecutionFailed, to: ExecutionRunning, wantErr: true},
		{name: "cannot wait before starting", from: ExecutionPending, to: ExecutionWaitingForUser, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			execution := Execution{Status: tt.from}
			err := execution.TransitionTo(tt.to)

			if tt.wantErr {
				if !errors.Is(err, ErrInvalidTransition) {
					t.Fatalf("TransitionTo() error = %v, want ErrInvalidTransition", err)
				}
				if execution.Status != tt.from {
					t.Fatalf("status changed to %q after rejected transition", execution.Status)
				}
				return
			}

			if err != nil {
				t.Fatalf("TransitionTo() unexpected error: %v", err)
			}
			if execution.Status != tt.to {
				t.Fatalf("status = %q, want %q", execution.Status, tt.to)
			}
		})
	}
}
