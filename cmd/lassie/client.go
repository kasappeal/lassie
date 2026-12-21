package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/executor/herdr"
	"github.com/kasappeal/lassie/internal/adapters/executor/herdrcore"
	"github.com/kasappeal/lassie/internal/domain"
)

// apiClient talks to the service over its Unix socket with a plain HTTP
// client whose dialer targets the socket path.
type apiClient struct {
	http *http.Client
}

func newAPIClient(socket string) *apiClient {
	return &apiClient{
		http: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", socket)
				},
			},
		},
	}
}

// do performs one request. When out is nil the raw body is returned instead,
// which is what --json prints.
func (c *apiClient) do(method, path string, body any, out any) (int, []byte, error) {
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encode request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	request, err := http.NewRequest(method, "http://lassie"+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := c.http.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("service did not answer on the socket: %w", err)
	}
	defer response.Body.Close()

	raw, err := io_ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, nil, err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return response.StatusCode, raw, fmt.Errorf("decode response: %w", err)
		}
	}
	return response.StatusCode, raw, nil
}

// upload posts a multipart form: the fields, plus every file as a "file"
// part. Files are streamed from disk, never read into memory as a whole.
func (c *apiClient) upload(path string, fields map[string]string, files []string, out any) (int, []byte, error) {
	for _, name := range files {
		if _, err := os.Stat(name); err != nil {
			return 0, nil, fmt.Errorf("attach file: %w", err)
		}
	}
	reader, writer := io.Pipe()
	form := multipart.NewWriter(writer)
	go func() {
		writer.CloseWithError(writeForm(form, fields, files))
	}()

	request, err := http.NewRequest(http.MethodPost, "http://lassie"+path, reader)
	if err != nil {
		reader.Close()
		return 0, nil, err
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	response, err := c.http.Do(request)
	reader.Close()
	if err != nil {
		return 0, nil, fmt.Errorf("service did not answer on the socket: %w", err)
	}
	defer response.Body.Close()

	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, nil, err
	}
	if out != nil && response.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			return response.StatusCode, raw, fmt.Errorf("decode response: %w", err)
		}
	}
	return response.StatusCode, raw, nil
}

func writeForm(form *multipart.Writer, fields map[string]string, files []string) error {
	for key, value := range fields {
		if err := form.WriteField(key, value); err != nil {
			return err
		}
	}
	for _, name := range files {
		part, err := form.CreateFormFile("file", filepath.Base(name))
		if err != nil {
			return err
		}
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		_, err = io.Copy(part, file)
		file.Close()
		if err != nil {
			return err
		}
	}
	return form.Close()
}

func io_ReadAll(reader interface{ Read([]byte) (int, error) }) ([]byte, error) {
	var buffer bytes.Buffer
	_, err := buffer.ReadFrom(reader)
	return buffer.Bytes(), err
}

type projectEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Worktree string `json:"worktree"`
}

func (c *apiClient) listProjects() ([]projectEntry, error) {
	var projects []projectEntry
	status, _, err := c.do(http.MethodGet, "/v1/projects", nil, &projects)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("service returned status %d", status)
	}
	return projects, nil
}

func runProjectsCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("projects", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the raw API response")
	if err := flags.Parse(args); err != nil {
		return err
	}

	projects, err := newAPIClient(paths.socket).listProjects()
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(projects)
	}
	for _, project := range projects {
		fmt.Printf("%s\t%s\tworktree: %s\n", project.Name, project.Path, project.Worktree)
	}
	return nil
}

type reloadEntry struct {
	Status          string   `json:"status"`
	MaxParallelRuns int      `json:"max_parallel_runs"`
	Projects        []string `json:"projects"`
	Workflows       []string `json:"workflows"`
}

func runReloadCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("reload", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the raw API response")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if len(flags.Args()) > 0 {
		return fmt.Errorf("usage: lassie reload [--json]")
	}

	status, raw, err := newAPIClient(paths.socket).do(http.MethodPost, "/v1/reload", nil, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		var errResp struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errResp) == nil && errResp.Error != "" {
			return fmt.Errorf("reload failed: %s", errResp.Error)
		}
		return fmt.Errorf("reload failed: %s", strings.TrimSpace(string(raw)))
	}
	if *asJSON {
		return printRawJSON(raw)
	}
	var response reloadEntry
	if err := json.Unmarshal(raw, &response); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	fmt.Printf("reloaded config (%d projects, %d workflows, max_parallel_runs: %d)\n",
		len(response.Projects), len(response.Workflows), response.MaxParallelRuns)
	return nil
}

func runWorkflowsCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("workflows", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the raw API response")
	if err := flags.Parse(args); err != nil {
		return err
	}

	var entries []struct {
		Name string `json:"name"`
	}
	status, raw, err := newAPIClient(paths.socket).do(http.MethodGet, "/v1/workflows", nil, &entries)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("service returned status %d", status)
	}
	if *asJSON {
		return printRawJSON(raw)
	}
	for _, entry := range entries {
		fmt.Println(entry.Name)
	}
	return nil
}

// parseFlagsAnywhere parses flags placed before or after the positional
// arguments, as the help shows them (`status <run-id> [--json]`). The flag
// package alone stops at the first positional argument.
func parseFlagsAnywhere(flags *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		args = flags.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

func runStatusCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the raw API response")
	rest, err := parseFlagsAnywhere(flags, args)
	if err != nil {
		return err
	}

	if len(rest) == 0 {
		if err := runStatus(paths); err != nil && err != errSilent {
			return err
		}
		return errSilent
	}

	run, err := fetchRun(paths, rest[0])
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(run)
	}
	fmt.Printf("run %s\nstatus: %s\nproject: %s\nworkflow: %s\n", run.ID, run.Status, run.Project, run.Workflow)
	if run.Task.Title != "" {
		fmt.Printf("title: %s\n", run.Task.Title)
	}
	if run.Task.Slug != "" {
		fmt.Printf("slug: %s\n", run.Task.Slug)
	}
	if len(run.Steps) > 0 {
		fmt.Println("steps:")
		for _, step := range run.Steps {
			fmt.Printf("  %-16s %s\n", step.Status, step.StepID)
			if step.Error != "" {
				fmt.Printf("  error: %s\n", step.Error)
			}
		}
	}
	return nil
}

type runEntry struct {
	ID         string            `json:"id"`
	Status     string            `json:"status"`
	Project    string            `json:"project"`
	Workflow   string            `json:"workflow"`
	BaseCommit string            `json:"base_commit"`
	Source     string            `json:"source"`
	Metadata   map[string]string `json:"metadata"`
	Warnings   []string          `json:"warnings"`
	Task       struct {
		Title string `json:"title"`
		Slug  string `json:"slug"`
		Input string `json:"input"`
	} `json:"task"`
	Steps []struct {
		StepID string `json:"step_id"`
		Status string `json:"status"`
		Error  string `json:"error"`
	} `json:"steps"`
}

func runPsCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("ps", flag.ContinueOnError)
	project := flags.String("project", "", "filter runs by project")
	statusFilter := flags.String("status", "", "filter runs by status")
	asJSON := flags.Bool("json", false, "print the raw API response")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if len(flags.Args()) > 0 {
		return fmt.Errorf("usage: lassie ps [--project <name>] [--status <status>] [--json]")
	}

	query := url.Values{}
	if *project != "" {
		query.Set("project", *project)
	}
	if *statusFilter != "" {
		query.Set("status", *statusFilter)
	}
	path := "/v1/runs"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}

	var runs []runEntry
	status, raw, err := newAPIClient(paths.socket).do(http.MethodGet, path, nil, &runs)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("service returned status %d: %s", status, strings.TrimSpace(string(raw)))
	}
	if *asJSON {
		return printRawJSON(raw)
	}
	for _, run := range runs {
		workflow := run.Workflow
		if workflow == "" {
			workflow = "-"
		}
		slug := run.Task.Slug
		if slug == "" {
			slug = "-"
		}
		title := run.Task.Title
		if title == "" {
			title = strings.Join(strings.Fields(run.Task.Input), " ")
		}
		fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\n", run.ID, run.Status, run.Project, workflow, slug, title)
	}
	return nil
}

func fetchRun(paths runtimePaths, runID string) (runEntry, error) {
	var run runEntry
	status, raw, err := newAPIClient(paths.socket).do(http.MethodGet, "/v1/runs/"+runID, nil, &run)
	if err != nil {
		return runEntry{}, err
	}
	if status == http.StatusNotFound {
		return runEntry{}, fmt.Errorf("run %q does not exist", runID)
	}
	if status != http.StatusOK {
		return runEntry{}, fmt.Errorf("service returned status %d: %s", status, strings.TrimSpace(string(raw)))
	}
	return run, nil
}

func runRunCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	project := flags.String("project", "", "run against this registered project instead of the one containing the working directory")
	workflowName := flags.String("workflow", "", "preselect this workflow: the run is still coordinated; the coordinator skips triage")
	flags.StringVar(workflowName, "w", "", "preselect this workflow: the run is still coordinated; the coordinator skips triage")
	title := flags.String("title", "", "concise task title (defaults to a title derived from the task input)")
	source := flags.String("source", "", "opaque run source stored with the run (defaults to the source of the run in $LASSIE_RUN_ID)")
	var files stepList
	flags.Var(&files, "file", "attach this file to the task as an artifact (repeatable)")
	asJSON := flags.Bool("json", false, "print the raw API response")
	if err := flags.Parse(args); err != nil {
		return err
	}
	rest := flags.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: lassie run [-w <workflow>] [--title <title>] [--source <source>] [--file <path>...] <task input...>")
	}
	input := strings.Join(rest, " ")

	projects, err := newAPIClient(paths.socket).listProjects()
	if err != nil {
		return err
	}

	chosen := *project
	if chosen == "" {
		byName := map[string]string{}
		for _, entry := range projects {
			byName[entry.Name] = entry.Path
		}
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("resolve working directory: %w", err)
		}
		chosen, err = inferProject(filepath.Clean(cwd), byName)
		if err != nil {
			return err
		}
	}

	body := map[string]string{
		"project":  chosen,
		"workflow": *workflowName,
		"input":    input,
	}
	if *title != "" {
		body["title"] = *title
	}
	runSource, err := resolveRunSource(paths, flags, *source)
	if err != nil {
		return err
	}
	if runSource != "" {
		body["source"] = runSource
	}

	var run runEntry
	var status int
	var raw []byte
	if len(files) > 0 {
		// An upload may take longer than the default request timeout.
		status, raw, err = newPollClient(paths.socket).upload("/v1/runs", body, files, &run)
	} else {
		status, raw, err = newAPIClient(paths.socket).do(http.MethodPost, "/v1/runs", body, &run)
	}
	if err != nil {
		return err
	}
	if status != http.StatusCreated {
		return fmt.Errorf("submit failed (status %d): %s", status, strings.TrimSpace(string(raw)))
	}
	if *asJSON {
		return printJSON(run)
	}
	for _, warning := range run.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	fmt.Printf("submitted run %s (status %s, project %s)\n", run.ID, run.Status, run.Project)
	return nil
}

// resolveRunSource returns the --source value when it was given (even empty).
// Otherwise, inside a coordinator session ($LASSIE_RUN_ID set), a new run
// inherits the source of that run, so follow-up work reports to the same
// place. The API itself knows nothing about parent runs.
func resolveRunSource(paths runtimePaths, flags *flag.FlagSet, source string) (string, error) {
	given := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "source" {
			given = true
		}
	})
	if given {
		return source, nil
	}
	parentID := os.Getenv("LASSIE_RUN_ID")
	if parentID == "" {
		return "", nil
	}
	parent, err := fetchRun(paths, parentID)
	if err != nil {
		return "", fmt.Errorf("inherit source from run %s ($LASSIE_RUN_ID): %w", parentID, err)
	}
	return parent.Source, nil
}

func runEventsCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("events", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the raw API response")
	rest, err := parseFlagsAnywhere(flags, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return fmt.Errorf("usage: lassie events <run-id> [--json]")
	}

	type eventEntry struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	var events []eventEntry
	status, raw, err := newAPIClient(paths.socket).do(http.MethodGet, "/v1/runs/"+rest[0]+"/events", nil, &events)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		return fmt.Errorf("run %q does not exist", rest[0])
	}
	if status != http.StatusOK {
		return fmt.Errorf("service returned status %d: %s", status, strings.TrimSpace(string(raw)))
	}
	if *asJSON {
		return printRawJSON(raw)
	}
	for _, event := range events {
		fmt.Printf("%s\t%s\n", event.ID, event.Type)
	}
	return nil
}

// runCancelCommand stops a queued, running, or waiting run at the user's
// request.
func runCancelCommand(paths runtimePaths, args []string) error {
	rest := args
	if len(rest) != 1 {
		return fmt.Errorf("usage: lassie cancel <run-id>")
	}
	var response struct {
		Status string `json:"status"`
	}
	status, raw, err := newAPIClient(paths.socket).do(http.MethodPost, "/v1/runs/"+rest[0]+"/cancel", nil, &response)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("cancel failed (status %d): %s", status, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("run %s cancelled\n", rest[0])
	return nil
}

// runDeleteCommand removes a settled run and its worktree, branch, artifacts,
// and Herdr workspace.
func runDeleteCommand(paths runtimePaths, args []string) error {
	rest := args
	if len(rest) != 1 {
		return fmt.Errorf("usage: lassie delete <run-id>")
	}
	var response struct {
		Status string `json:"status"`
	}
	status, raw, err := newAPIClient(paths.socket).do(http.MethodDelete, "/v1/runs/"+rest[0], nil, &response)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("delete failed (status %d): %s", status, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("run %s deleted\n", rest[0])
	return nil
}

// runAnswerCommand delivers the user's reply to a run waiting for them: the
// coordinator receives it as a new message and continues the run.
func runAnswerCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("answer", flag.ContinueOnError)
	if err := flags.Parse(args); err != nil {
		return err
	}
	rest := flags.Args()
	if len(rest) < 2 {
		return fmt.Errorf("usage: lassie answer <run-id> <answer...>")
	}
	runID := rest[0]
	answer := strings.Join(rest[1:], " ")

	var response struct {
		Status string `json:"status"`
	}
	status, raw, err := newPollClient(paths.socket).do(http.MethodPost, "/v1/runs/"+runID+"/answer", map[string]string{
		"answer": answer,
	}, &response)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("answer failed (status %d): %s", status, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("delivered to run %s (status %s)\n", runID, response.Status)
	return nil
}

// runMessageCommand delivers a message to a running or settled run's
// coordinator: it arrives as a new prompt and the run state does not change.
func runMessageCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("message", flag.ContinueOnError)
	if err := flags.Parse(args); err != nil {
		return err
	}
	rest := flags.Args()
	if len(rest) < 2 {
		return fmt.Errorf("usage: lassie message <run-id> <message...>")
	}
	runID := rest[0]
	message := strings.Join(rest[1:], " ")

	var response struct {
		Status string `json:"status"`
	}
	status, raw, err := newPollClient(paths.socket).do(http.MethodPost, "/v1/runs/"+runID+"/message", map[string]string{
		"message": message,
	}, &response)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("message failed (status %d): %s", status, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("delivered to run %s (status %s)\n", runID, response.Status)
	return nil
}

// attachCommandFor is the command that attaches the calling terminal to a
// session, by the executor recorded in the run's metadata. Takeover is a Herdr
// feature: hc has no equivalent.
func attachCommandFor(executor, session string, takeover bool) ([]string, error) {
	switch executor {
	case domain.ExecutorHerdrcore, domain.ExecutorHerdrapp:
		if takeover {
			return nil, fmt.Errorf("--takeover is only supported by the herdr executor, not %s", executor)
		}
		return herdrcore.Attach(session), nil
	default:
		command := herdr.Attach(session)
		if takeover {
			command = append(command, "--takeover")
		}
		return command, nil
	}
}

// runAttachCommand connects the user's foreground terminal to the run's agent
// session. Herdr runs can be attached (takeover moves the session out of
// Herdr's window into the calling terminal), herdr-core and herdr-app runs
// attach with hc; orca and t3 runs are rejected because they have no
// attachable session.
func runAttachCommand(paths runtimePaths, args []string) error {
	flags := flag.NewFlagSet("attach", flag.ContinueOnError)
	takeover := flags.Bool("takeover", false, "move the session out of Herdr's window into this terminal")
	rest, err := parseFlagsAnywhere(flags, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return fmt.Errorf("usage: lassie attach <run-id> [--takeover]")
	}

	run, err := fetchRun(paths, rest[0])
	if err != nil {
		return err
	}
	if run.Metadata["executor"] == domain.ExecutorOrca {
		return fmt.Errorf("attach is not supported for orca runs — open the run's workspace in Orca")
	}
	if run.Metadata["executor"] == domain.ExecutorT3 {
		return fmt.Errorf("attach is not supported for t3 runs — open the run's thread in T3")
	}
	agentName := run.Metadata["agent_name"]
	if agentName == "" {
		return fmt.Errorf("run %s has no attachable session yet (executor %q)", run.ID, run.Metadata["executor"])
	}

	command, err := attachCommandFor(run.Metadata["executor"], agentName, *takeover)
	if err != nil {
		return err
	}
	attach := exec.Command(command[0], command[1:]...)
	attach.Stdin = os.Stdin
	attach.Stdout = os.Stdout
	attach.Stderr = os.Stderr
	if err := attach.Run(); err != nil {
		return fmt.Errorf("attach to agent %q: %w", agentName, err)
	}
	return nil
}

func printJSON(body any) error {
	encoded, err := json.MarshalIndent(body, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(encoded))
	return nil
}

func printRawJSON(raw []byte) error {
	fmt.Println(string(raw))
	return nil
}
