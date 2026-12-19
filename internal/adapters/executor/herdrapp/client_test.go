package herdrapp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/executor/herdrapp"
)

type response struct {
	output string
	err    error
}

type call struct {
	args []string
}

type fakeRunner struct {
	calls     []call
	responses []response
}

func (r *fakeRunner) Output(ctx context.Context, args ...string) (string, error) {
	r.calls = append(r.calls, call{args: args})
	if len(r.responses) == 0 {
		return "", errors.New("unexpected herdr-app call: " + strings.Join(args, " "))
	}
	next := r.responses[0]
	r.responses = r.responses[1:]
	return next.output, next.err
}

func (r *fakeRunner) argStrings() []string {
	out := make([]string, len(r.calls))
	for i, call := range r.calls {
		out[i] = strings.Join(call.args, " ")
	}
	return out
}

func TestCreateSpace(t *testing.T) {
	ctx := context.Background()

	t.Run("builds the documented args and parses the space id", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: `{"space_id":"space-1"}`}}}
		spaceID, err := herdrapp.NewClient(runner).CreateSpace(ctx, "🐶 Fix it", "/worktree")
		if err != nil {
			t.Fatalf("CreateSpace() unexpected error: %v", err)
		}
		if spaceID != "space-1" {
			t.Errorf("spaceID = %q, want space-1", spaceID)
		}
		want := "do space.new --name 🐶 Fix it --folder /worktree --focus false"
		if got := runner.argStrings()[0]; got != want {
			t.Errorf("args = %q, want %q", got, want)
		}
	})

	t.Run("tolerant response shapes", func(t *testing.T) {
		cases := []struct {
			name   string
			output string
		}{
			{"nested space object", `{"space":{"id":"space-1"}}`},
			{"envelope result", `{"result":{"space_id":"space-1"}}`},
			{"plain id", `{"id":"space-1"}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				runner := &fakeRunner{responses: []response{{output: tc.output}}}
				spaceID, err := herdrapp.NewClient(runner).CreateSpace(ctx, "🐶 Fix", "/worktree")
				if err != nil {
					t.Fatalf("CreateSpace() unexpected error: %v", err)
				}
				if spaceID != "space-1" {
					t.Errorf("spaceID = %q, want space-1", spaceID)
				}
			})
		}
	})

	t.Run("closes the auto-created shell tab when the response yields its id", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"space":{"id":"space-1"},"tab":{"id":"tab-shell"}}`},
			{output: `{}`},
		}}
		spaceID, err := herdrapp.NewClient(runner).CreateSpace(ctx, "🐶 Fix", "/worktree")
		if err != nil {
			t.Fatalf("CreateSpace() unexpected error: %v", err)
		}
		if spaceID != "space-1" {
			t.Errorf("spaceID = %q, want space-1", spaceID)
		}
		want := []string{
			"do space.new --name 🐶 Fix --folder /worktree --focus false",
			"do tab.close --id tab-shell --confirmed true",
		}
		if got := runner.argStrings(); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("calls = %v, want %v", got, want)
		}
	})

	t.Run("auto shell close failure stays best-effort", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"space_id":"space-1","tab_id":"tab-shell"}`},
			{err: errors.New("tab.close failed")},
		}}
		if _, err := herdrapp.NewClient(runner).CreateSpace(ctx, "🐶 Fix", "/worktree"); err != nil {
			t.Fatalf("CreateSpace() error = %v, want best-effort close", err)
		}
	})

	t.Run("missing space id is an error", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: `{"terminal":"t9"}`}}}
		if _, err := herdrapp.NewClient(runner).CreateSpace(ctx, "🐶 Fix", "/worktree"); err == nil {
			t.Fatal("CreateSpace() error = nil, want missing id error")
		}
	})

	t.Run("runner error is surfaced", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: errors.New("no Herdr window at /tmp/sock")}}}
		if _, err := herdrapp.NewClient(runner).CreateSpace(ctx, "🐶 Fix", "/worktree"); err == nil || !strings.Contains(err.Error(), "no Herdr window") {
			t.Fatalf("CreateSpace() error = %v, want no-window error", err)
		}
	})
}

func TestCreateTab(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		output string
		want   string
	}{
		{"flat id", `{"tab_id":"tab-1"}`, "tab-1"},
		{"nested tab", `{"tab":{"id":"tab-1"}}`, "tab-1"},
		{"plain id", `{"id":"tab-1"}`, "tab-1"},
		{"envelope", `{"result":{"tab_id":"tab-1"}}`, "tab-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{responses: []response{{output: tc.output}}}
			tabID, err := herdrapp.NewClient(runner).CreateTab(ctx, "space-1", "coordinator")
			if err != nil {
				t.Fatalf("CreateTab() unexpected error: %v", err)
			}
			if tabID != tc.want {
				t.Errorf("tabID = %q, want %q", tabID, tc.want)
			}
			wantArgs := "do tab.new --space space-1 --name coordinator"
			if got := runner.argStrings()[0]; got != wantArgs {
				t.Errorf("args = %q, want %q", got, wantArgs)
			}
		})
	}

	t.Run("missing tab id is an error", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: `{"pane":"p1","terminal":"t1"}`}}}
		if _, err := herdrapp.NewClient(runner).CreateTab(ctx, "space-1", "coordinator"); err == nil {
			t.Fatal("CreateTab() error = nil, want missing id error")
		}
	})
}

func TestRenameAndCloseArgs(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{output: `{}`}, {output: `{}`}, {output: `{}`}, {output: `{}`}}}
	client := herdrapp.NewClient(runner)
	if err := client.RenameSpace(ctx, "space-1", "🐶 New"); err != nil {
		t.Fatalf("RenameSpace() error = %v", err)
	}
	if err := client.CloseSpace(ctx, "space-1"); err != nil {
		t.Fatalf("CloseSpace() error = %v", err)
	}
	if err := client.RenameTab(ctx, "tab-1", "coordinator"); err != nil {
		t.Fatalf("RenameTab() error = %v", err)
	}
	if err := client.CloseTab(ctx, "tab-1"); err != nil {
		t.Fatalf("CloseTab() error = %v", err)
	}
	want := []string{
		"do space.rename --id space-1 --name 🐶 New",
		"do space.close --id space-1 --confirmed true",
		"do tab.rename --id tab-1 --name coordinator",
		"do tab.close --id tab-1 --confirmed true",
	}
	if got := runner.argStrings(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls = %v, want %v", got, want)
	}

	runner = &fakeRunner{responses: []response{{err: errors.New("boom")}}}
	if err := herdrapp.NewClient(runner).RenameSpace(ctx, "space-1", "x"); err == nil {
		t.Fatal("RenameSpace() error = nil, want surfaced error")
	}
}

func TestResolveTab(t *testing.T) {
	ctx := context.Background()

	t.Run("JSON spaces tabs terminals", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: `{"spaces":[{"space_id":"other","tabs":[{"tab_id":"tab-0","terminals":[{"name":"lassie-run1"}]}]},{"space_id":"space-1","tabs":[{"tab_id":"tab-1","name":"coordinator","terminals":[{"name":"lassie-other"}]},{"tab_id":"tab-2","terminals":[{"name":"lassie-run1"}]}]}]}`}}}
		tabID, err := herdrapp.NewClient(runner).ResolveTab(ctx, "space-1", "lassie-run1")
		if err != nil {
			t.Fatalf("ResolveTab() unexpected error: %v", err)
		}
		if tabID != "tab-2" {
			t.Errorf("tabID = %q, want tab-2", tabID)
		}
		if got := runner.argStrings()[0]; got != "ls" {
			t.Errorf("args = %q, want ls", got)
		}
	})

	t.Run("JSON envelope with id/name keys", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: `{"result":{"spaces":[{"id":"space-1","tabs":[{"id":"tab-3","terminals":[{"name":"lassie-run1"}]}]}]}}`}}}
		tabID, err := herdrapp.NewClient(runner).ResolveTab(ctx, "space-1", "lassie-run1")
		if err != nil {
			t.Fatalf("ResolveTab() unexpected error: %v", err)
		}
		if tabID != "tab-3" {
			t.Errorf("tabID = %q, want tab-3", tabID)
		}
	})

	t.Run("text fallback", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: "spaces:\n  space space-1\n    tab tab-7\n      terminal lassie-run1\n"}}}
		tabID, err := herdrapp.NewClient(runner).ResolveTab(ctx, "space-1", "lassie-run1")
		if err != nil {
			t.Fatalf("ResolveTab() unexpected error: %v", err)
		}
		if tabID != "tab-7" {
			t.Errorf("tabID = %q, want tab-7", tabID)
		}
	})

	t.Run("not found and runner error are errors", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: `{"spaces":[]}`}}}
		if _, err := herdrapp.NewClient(runner).ResolveTab(ctx, "space-1", "lassie-run1"); err == nil {
			t.Fatal("ResolveTab() error = nil, want not found error")
		}
		runner = &fakeRunner{responses: []response{{err: errors.New("no window")}}}
		if _, err := herdrapp.NewClient(runner).ResolveTab(ctx, "space-1", "lassie-run1"); err == nil {
			t.Fatal("ResolveTab() error = nil, want runner error")
		}
	})
}
