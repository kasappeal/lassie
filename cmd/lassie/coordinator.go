package main

import (
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// runCoordinatorCommand is the coordinator's side of the contract: one CLI
// verb per socket operation, all flags self-describing so an agent reads
// them instead of guessing argument positions. The run id defaults to
// $LASSIE_RUN_ID, which the coordinator's session carries.
func runCoordinatorCommand(paths runtimePaths, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: lassie coordinator <select-workflow|start-step|wait-step|report-step|request-user|add-artifact> [flags]\n" +
			"  every subcommand accepts --run <run-id> (defaults to $LASSIE_RUN_ID)")
	}
	command, rest := args[0], args[1:]

	flags := flag.NewFlagSet("coordinator "+command, flag.ContinueOnError)
	runID := flags.String("run", os.Getenv("LASSIE_RUN_ID"), "run id (defaults to $LASSIE_RUN_ID)")
	workflow := flags.String("workflow", "", "the workflow to select")
	reason := flags.String("reason", "", "why this workflow fits")
	title := flags.String("title", "", "concise 3-7 word task title")
	var steps stepList
	flags.Var(&steps, "step", "the step id (wait-step: repeat it to wait for the first of several steps)")
	prompt := flags.String("prompt", "", "briefing for the step agent")
	status := flags.String("status", "", "succeeded or failed")
	summary := flags.String("summary", "", "what happened")
	rewindTo := flags.String("rewind-to", "", "rewind to this step id on failure")
	question := flags.String("question", "", "what you need from the user")
	var files stepList
	flags.Var(&files, "file", "add-artifact: a file to add (repeatable)")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	if len(steps) > 1 && command != "wait-step" {
		return fmt.Errorf("only wait-step accepts more than one --step")
	}
	step := ""
	if len(steps) > 0 {
		step = steps[0]
	}

	// wait-step blocks until the worker settles, and an upload may be long;
	// the HTTP client must not time them out.
	client := newAPIClient(paths.socket)
	if command == "wait-step" || command == "add-artifact" {
		client = newPollClient(paths.socket)
	}

	if *runID == "" {
		return fmt.Errorf("no run id: pass --run <run-id> or set $LASSIE_RUN_ID")
	}

	switch command {
	case "select-workflow":
		if *workflow == "" {
			return fmt.Errorf(`usage: lassie coordinator select-workflow --workflow <name> [--title "..."] [--reason "..."] [--run <id>]`)
		}
		body := map[string]string{"workflow": *workflow, "reason": *reason}
		if *title != "" {
			body["title"] = *title
		}
		var selected struct {
			Status   string `json:"status"`
			Workflow string `json:"workflow"`
			Steps    []struct {
				ID     string `json:"id"`
				Intent string `json:"intent"`
				Group  string `json:"group"`
			} `json:"steps"`
		}
		status, raw, err := client.do(http.MethodPost, "/v1/runs/"+*runID+"/workflow", body, &selected)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return coordinatorOutput(status, raw)
		}
		// Plain text, not escaped JSON: the intents are the plan the
		// coordinator reads before briefing each worker.
		fmt.Printf("workflow %s selected. Steps and their intents (base each briefing on its intent):\n", selected.Workflow)
		for _, step := range selected.Steps {
			group := ""
			if step.Group != "" {
				group = " (parallel group " + step.Group + ")"
			}
			fmt.Printf("\n## step %s%s\n%s\n", step.ID, group, strings.TrimSpace(step.Intent))
		}
		return nil
	case "start-step":
		if step == "" || *prompt == "" {
			return fmt.Errorf(`usage: lassie coordinator start-step --step <id> --prompt "<briefing>" [--run <id>]`)
		}
		status, raw, err := client.do(http.MethodPost, "/v1/runs/"+*runID+"/steps/"+step+"/start",
			map[string]string{"prompt": *prompt}, &map[string]any{})
		if err != nil {
			return err
		}
		return coordinatorOutput(status, raw)
	case "wait-step":
		if step == "" {
			return fmt.Errorf(`usage: lassie coordinator wait-step --step <id> [--step <id>...] [--run <id>]`)
		}
		var outcome struct {
			Step   string `json:"step"`
			State  string `json:"state"`
			Output string `json:"output"`
		}
		path := "/v1/runs/" + *runID + "/steps/" + step + "/wait"
		if len(steps) > 1 {
			query := url.Values{"step": steps}
			path = "/v1/runs/" + *runID + "/wait?" + query.Encode()
		}
		status, raw, err := client.do(http.MethodGet, path, nil, &outcome)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return coordinatorOutput(status, raw)
		}
		fmt.Printf("step %s settled: %s\n", outcome.Step, outcome.State)
		// Plain text, not escaped JSON: the worker's final answer is what
		// the coordinator judges.
		if outcome.Output != "" {
			fmt.Printf("\nworker output (end of its screen):\n%s\n", outcome.Output)
		}
		return nil
	case "report-step":
		if step == "" || *status == "" {
			return fmt.Errorf(`usage: lassie coordinator report-step --step <id> --status succeeded|failed --summary "..." [--rewind-to <step-id>] [--run <id>]`)
		}
		if *rewindTo != "" && *status != "failed" {
			return fmt.Errorf("--rewind-to is only valid when --status is failed")
		}
		body := map[string]string{"status": *status, "summary": *summary}
		if *rewindTo != "" {
			body["rewind_to"] = *rewindTo
		}
		status, raw, err := client.do(http.MethodPost, "/v1/runs/"+*runID+"/steps/"+step+"/report",
			body, &map[string]any{})
		if err != nil {
			return err
		}
		return coordinatorOutput(status, raw)
	case "request-user":
		if *question == "" {
			return fmt.Errorf(`usage: lassie coordinator request-user --question "<what you need>" [--step <id>] [--run <id>]`)
		}
		status, raw, err := client.do(http.MethodPost, "/v1/runs/"+*runID+"/user-request",
			map[string]string{"question": *question, "step": step}, &map[string]any{})
		if err != nil {
			return err
		}
		return coordinatorOutput(status, raw)
	case "add-artifact":
		if len(files) == 0 {
			return fmt.Errorf(`usage: lassie coordinator add-artifact --file <path> [--file <path>...] [--step <id>] [--run <id>]`)
		}
		fields := map[string]string{}
		if step != "" {
			fields["step"] = step
		}
		status, raw, err := client.upload("/v1/runs/"+*runID+"/artifacts", fields, files, nil)
		if err != nil {
			return err
		}
		if status == http.StatusCreated {
			status = http.StatusOK
		}
		return coordinatorOutput(status, raw)
	default:
		return fmt.Errorf("unknown coordinator command %q", command)
	}
}

// coordinatorOutput surfaces service responses: errors verbatim (they carry
// the contract violation), success as the raw JSON the coordinator reads.
func coordinatorOutput(status int, raw []byte) error {
	if status == http.StatusOK {
		fmt.Println(strings.TrimSpace(string(raw)))
		return nil
	}
	return fmt.Errorf("lassie coordinator: %s", strings.TrimSpace(string(raw)))
}

// newPollClient is an API client without a request timeout, for the wait-step
// long poll and for answer/message, which may wait on setup_script.
func newPollClient(socket string) *apiClient {
	client := newAPIClient(socket)
	client.http.Timeout = 24 * time.Hour
	return client
}

// stepList collects a repeated --step flag.
type stepList []string

func (l *stepList) String() string { return strings.Join(*l, ",") }

func (l *stepList) Set(value string) error {
	*l = append(*l, value)
	return nil
}
