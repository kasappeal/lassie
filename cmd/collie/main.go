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
			fmt.Fprintln(os.Stderr, "collie:", err)
		}
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: collie <serve|up|down|status|attach|projects|workflows|run|events> [arguments]")
	}

	command, rest := args[0], args[1:]
	paths := currentRuntimePaths()

	switch command {
	case "serve":
		return runServe(paths)
	case "up":
		flags := flag.NewFlagSet("up", flag.ContinueOnError)
		detached := flags.Bool("d", false, "run detached in the background")
		if err := flags.Parse(rest); err != nil {
			return err
		}
		return runUp(paths, *detached)
	case "down":
		return runDown(paths)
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
	case "events":
		return runEventsCommand(paths, rest)
	case "answer":
		return runAnswerCommand(paths, rest)
	case "cancel":
		return runCancelCommand(paths, rest)
	case "coordinator":
		return runCoordinatorCommand(paths, rest)
	default:
		return fmt.Errorf("unknown command %q", command)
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
		runtimeDir = os.TempDir() + "/collie-runtime"
	}
	return deriveRuntimePaths(configHome, dataHome, runtimeDir)
}
