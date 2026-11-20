package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// runCoordinatorCommand is the coordinator's side of the contract: one CLI
// verb per socket operation. The run id defaults to $COLLIE_RUN_ID, which
// the coordinator's session carries, so the commands stay short.
func runCoordinatorCommand(paths runtimePaths, args []string) error {
	runID := os.Getenv("COLLIE_RUN_ID")

	if len(args) == 0 {
		return fmt.Errorf("usage: collie coordinator <briefing|select-workflow|start-step|wait-step|report-step|request-user> [args] (run id defaults to $COLLIE_RUN_ID)")
	}
	command, rest := args[0], args[1:]

	flags := flag.NewFlagSet("coordinator", flag.ContinueOnError)
	if err := flags.Parse(rest); err != nil {
		return err
	}
	rest = flags.Args()

	// wait-step blocks until the worker settles; the HTTP client must not
	// time the poll out.
	client := newAPIClient(paths.socket)
	if command == "wait-step" {
		client = newPollClient(paths.socket)
	}

	resolveRunID := func() (string, error) {
		if len(rest) > 0 {
			return rest[0], nil
		}
		if runID == "" {
			return "", fmt.Errorf("no run id: pass one or set $COLLIE_RUN_ID")
		}
		return runID, nil
	}

	switch command {
	case "briefing":
		id, err := resolveRunID()
		if err != nil {
			return err
		}
		var briefing map[string]any
		status, raw, err := client.do(http.MethodGet, "/v1/runs/"+id+"/briefing", nil, &briefing)
		if err != nil {
			return err
		}
		return coordinatorOutput(status, raw)
	case "select-workflow":
		id, err := resolveRunID()
		if err != nil {
			return err
		}
		rest, workflow, err := shiftArg(rest)
		if err != nil {
			return fmt.Errorf("usage: collie coordinator select-workflow <workflow> [--reason ...]")
		}
		reasonFlags := flag.NewFlagSet("select-workflow", flag.ContinueOnError)
		reason := reasonFlags.String("reason", "", "why this workflow fits")
		if err := reasonFlags.Parse(rest); err != nil {
			return err
		}
		status, raw, err := client.do(http.MethodPost, "/v1/runs/"+id+"/workflow",
			map[string]string{"workflow": workflow, "reason": *reason}, &map[string]any{})
		if err != nil {
			return err
		}
		return coordinatorOutput(status, raw)
	case "start-step":
		id, err := resolveRunID()
		if err != nil {
			return err
		}
		rest, stepID, err := shiftArg(rest)
		if err != nil {
			return fmt.Errorf("usage: collie coordinator start-step <step> --prompt \"<briefing>\"")
		}
		promptFlags := flag.NewFlagSet("start-step", flag.ContinueOnError)
		prompt := promptFlags.String("prompt", "", "briefing for the step agent")
		if err := promptFlags.Parse(rest); err != nil {
			return err
		}
		status, raw, err := client.do(http.MethodPost, "/v1/runs/"+id+"/steps/"+stepID+"/start",
			map[string]string{"prompt": *prompt}, &map[string]any{})
		if err != nil {
			return err
		}
		return coordinatorOutput(status, raw)
	case "wait-step":
		id, err := resolveRunID()
		if err != nil {
			return err
		}
		_, stepID, err := shiftArg(rest)
		if err != nil {
			return fmt.Errorf("usage: collie coordinator wait-step <step>")
		}
		var outcome struct {
			Step  string `json:"step"`
			State string `json:"state"`
		}
		status, raw, err := client.do(http.MethodGet, "/v1/runs/"+id+"/steps/"+stepID+"/wait", nil, &outcome)
		if err != nil {
			return err
		}
		if err := coordinatorOutput(status, raw); err != nil {
			return err
		}
		fmt.Printf("step %s settled: %s\n", outcome.Step, outcome.State)
		return nil
	case "report-step":
		id, err := resolveRunID()
		if err != nil {
			return err
		}
		rest, stepID, err := shiftArg(rest)
		if err != nil {
			return fmt.Errorf("usage: collie coordinator report-step <step> --status succeeded|failed --summary \"...\"")
		}
		reportFlags := flag.NewFlagSet("report-step", flag.ContinueOnError)
		status := reportFlags.String("status", "", "succeeded or failed")
		summary := reportFlags.String("summary", "", "what happened")
		if err := reportFlags.Parse(rest); err != nil {
			return err
		}
		if *status == "" {
			return fmt.Errorf("--status is required (succeeded or failed)")
		}
		responseStatus, raw, err := client.do(http.MethodPost, "/v1/runs/"+id+"/steps/"+stepID+"/report",
			map[string]string{"status": *status, "summary": *summary}, &map[string]any{})
		if err != nil {
			return err
		}
		return coordinatorOutput(responseStatus, raw)
	case "request-user":
		id, err := resolveRunID()
		if err != nil {
			return err
		}
		rest, question, err := shiftArg(rest)
		if err != nil {
			return fmt.Errorf("usage: collie coordinator request-user \"<question>\" [--step <step>]")
		}
		questionFlags := flag.NewFlagSet("request-user", flag.ContinueOnError)
		step := questionFlags.String("step", "", "step the question is about")
		if err := questionFlags.Parse(rest); err != nil {
			return err
		}
		question = strings.Join(append([]string{question}, questionFlags.Args()...), " ")
		status, raw, err := client.do(http.MethodPost, "/v1/runs/"+id+"/user-request",
			map[string]string{"question": question, "step": *step}, &map[string]any{})
		if err != nil {
			return err
		}
		return coordinatorOutput(status, raw)
	default:
		return fmt.Errorf("unknown coordinator command %q", command)
	}
}

// shiftArg pops the first positional argument.
func shiftArg(args []string) ([]string, string, error) {
	if len(args) == 0 {
		return nil, "", fmt.Errorf("missing argument")
	}
	return args[1:], args[0], nil
}

// coordinatorOutput surfaces service responses: errors verbatim (they carry
// the contract violation), success as the raw JSON the coordinator reads.
func coordinatorOutput(status int, raw []byte) error {
	if status == http.StatusOK {
		fmt.Println(strings.TrimSpace(string(raw)))
		return nil
	}
	return fmt.Errorf("collie coordinator: %s", strings.TrimSpace(string(raw)))
}

// newPollClient is an API client without a request timeout, for the wait-step
// long poll.
func newPollClient(socket string) *apiClient {
	client := newAPIClient(socket)
	client.http.Timeout = 24 * time.Hour
	return client
}
