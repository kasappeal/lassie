package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		if err != errSilent {
			fmt.Fprintln(os.Stderr, "lassie:", err)
		}
		os.Exit(1)
	}
}

const helpText = `Lassie is a self-hosted software factory control plane.

Usage:
  lassie <command> [arguments]

Service lifecycle:
  up [-d]                        start the service; -d spawns it detached
  down                           stop the service and wait for the drain
  reload [--json]                reload config.yaml and workflow files
  doctor [--json]                review the whole setup (config, workflows, scripts, binaries)

Runs:
  run [-w <workflow>] [--project <name>] [--title <title>] [--source <source>] [--file <path>...] <task input...>
                                 submit a task: always coordinated; -w preselects
                                 the workflow (the coordinator skips triage);
                                 --file attaches a file to the task (repeatable)
  ps [--project <name>] [--status <status>] [--json]
                                 list runs, newest first
  status <run-id> [--json]       run header, steps, and metadata
  events <run-id> [--json]       the append-only event history
  attach <run-id> [--takeover]   step into the run's agent session
  answer <run-id> <reply...>     resume a waiting coordinated run
  message <run-id> <message...>  message a run's coordinator
  cancel <run-id>                stop a queued, running, or waiting run
  delete <run-id>                remove a settled run and its worktree/artifacts

Catalog:
  projects [--json]              registered projects
  workflows [--json]             available workflows

Coordinator control (driven by coordinator sessions, useful for debugging):
  coordinator select-workflow|start-step|wait-step|report-step|request-user|add-artifact
                                 [flags] — every subcommand takes --run <id>

Configuration and workflows live under $XDG_CONFIG_HOME/lassie; state,
artifacts, and worktrees under $XDG_DATA_HOME/lassie. See docs/ in the
repository for the full reference.`

// dispatch routes one invocation. Commands that need the runtime paths get
// them resolved once; help needs nothing.
func dispatch(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Println(helpText)
		return nil
	}

	command, rest := args[0], args[1:]
	paths := currentRuntimePaths()

	switch command {
	case "up":
		flags := flag.NewFlagSet("up", flag.ContinueOnError)
		detached := flags.Bool("d", false, "run detached in the background")
		if err := flags.Parse(rest); err != nil {
			return err
		}
		return runUp(paths, *detached)
	case "down":
		return runDown(paths)
	case "reload":
		return runReloadCommand(paths, rest)
	case "doctor":
		return runDoctorCommand(paths, rest)
	case "status":
		return runStatusCommand(paths, rest)
	case "attach":
		return runAttachCommand(paths, rest)
	case "projects":
		return runProjectsCommand(paths, rest)
	case "workflows":
		return runWorkflowsCommand(paths, rest)
	case "run":
		return runRunCommand(paths, rest)
	case "ps":
		return runPsCommand(paths, rest)
	case "events":
		return runEventsCommand(paths, rest)
	case "answer":
		return runAnswerCommand(paths, rest)
	case "message":
		return runMessageCommand(paths, rest)
	case "cancel":
		return runCancelCommand(paths, rest)
	case "delete":
		return runDeleteCommand(paths, rest)
	case "coordinator":
		return runCoordinatorCommand(paths, rest)
	default:
		return fmt.Errorf("unknown command %q\nrun `lassie help` for the command list", command)
	}
}

// currentRuntimePaths resolves the XDG roots of this environment.
func currentRuntimePaths() runtimePaths {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}

	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		dataHome = filepath.Join(home, ".local", "share")
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = os.TempDir() + "/lassie-runtime"
	}
	return deriveRuntimePaths(configHome, dataHome, runtimeDir)
}
