package domain

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRunStatusIsFinal(t *testing.T) {
	tests := []struct {
		status RunStatus
		want   bool
	}{
		{status: RunQueued, want: false},
		{status: RunRunning, want: false},
		{status: RunWaitingForUser, want: false},
		{status: RunSucceeded, want: true},
		{status: RunFailed, want: true},
		{status: RunCancelled, want: true},
	}

	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			if got := tt.status.IsFinal(); got != tt.want {
				t.Errorf("RunStatus(%q).IsFinal() = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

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

func TestDeriveTaskTitle(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "empty or whitespace input",
			input: "   \n\t  \n ",
			want:  "",
		},
		{
			name:  "short single line",
			input: "Fix the off-by-one in the pagination",
			want:  "Fix the off-by-one in the pagination",
		},
		{
			name:  "skips leading blank lines and takes first clause before colon",
			input: "\n  \nFix the count of changes: it only shows the number of programs\nthat changed",
			want:  "Fix the count of changes",
		},
		{
			name:  "takes first clause before sentence period",
			input: "Fix the validation error. Ensure unit tests cover empty fields.",
			want:  "Fix the validation error",
		},
		{
			name:  "preserves filenames with dots inside clause",
			input: "Update server.go to support task titles. Also update tests.",
			want:  "Update server.go to support task titles",
		},
		{
			name:  "collapses consecutive whitespace",
			input: "  Refactor   the\t\tscheduler   queue  \nMore details here",
			want:  "Refactor the scheduler queue",
		},
		{
			name:  "truncates cleanly at word boundary to at most 60 chars with ellipsis",
			input: "Implement deterministic task title and slug derivation across all packages in the control plane",
			want:  "Implement deterministic task title and slug derivation…",
		},
		{
			name:  "truncates single long token without spaces to 60 runes",
			input: strings.Repeat("a", 75),
			want:  strings.Repeat("a", 59) + "…",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DeriveTaskTitle(tt.input)
			if got != tt.want {
				t.Errorf("DeriveTaskTitle(%q) = %q, want %q", tt.input, got, tt.want)
			}
			if utf8.RuneCountInString(got) > 60 {
				t.Errorf("DeriveTaskTitle(%q) length = %d runes, want <= 60", tt.input, utf8.RuneCountInString(got))
			}
		})
	}
}

func TestDeriveTaskSlug(t *testing.T) {
	tests := []struct {
		name  string
		title string
		want  string
	}{
		{
			name:  "empty title",
			title: "",
			want:  "",
		},
		{
			name:  "basic title to kebab-case",
			title: "Fix the validation error",
			want:  "fix-the-validation-error",
		},
		{
			name:  "collapses consecutive punctuation and trims leading and trailing hyphens",
			title: "  --- Fix: the (off-by-one) & pagination! --- ",
			want:  "fix-the-off-by-one-pagination",
		},
		{
			name:  "strips trailing ellipsis from truncated title",
			title: "Implement deterministic task title and slug derivation…",
			want:  "implement-deterministic-task-title-and",
		},
		{
			name:  "enforces max 40 chars and trims trailing hyphen",
			title: "Add support for very long task titles that exceed forty characters easily",
			want:  "add-support-for-very-long-task-titles",
		},
		{
			name:  "truncates single long alphanumeric word to 40 chars",
			title: strings.Repeat("B", 55),
			want:  strings.Repeat("b", 40),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DeriveTaskSlug(tt.title)
			if got != tt.want {
				t.Errorf("DeriveTaskSlug(%q) = %q, want %q", tt.title, got, tt.want)
			}
			if len(got) > 40 {
				t.Errorf("DeriveTaskSlug(%q) len = %d, want <= 40", tt.title, len(got))
			}
			if strings.HasPrefix(got, "-") || strings.HasSuffix(got, "-") {
				t.Errorf("DeriveTaskSlug(%q) = %q has leading or trailing hyphen", tt.title, got)
			}
			if strings.Contains(got, "--") {
				t.Errorf("DeriveTaskSlug(%q) = %q has consecutive hyphens", tt.title, got)
			}
		})
	}
}
