package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	config "github.com/kasappeal/lassie/internal/adapters/config"
	fakeexecutor "github.com/kasappeal/lassie/internal/adapters/executor/fake"
	herdrexecutor "github.com/kasappeal/lassie/internal/adapters/executor/herdr"
	herdrappexecutor "github.com/kasappeal/lassie/internal/adapters/executor/herdrapp"
	herdrcoreexecutor "github.com/kasappeal/lassie/internal/adapters/executor/herdrcore"
	orcaexecutor "github.com/kasappeal/lassie/internal/adapters/executor/orca"
	t3executor "github.com/kasappeal/lassie/internal/adapters/executor/t3"
	"github.com/kasappeal/lassie/internal/adapters/git"
	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	workflow "github.com/kasappeal/lassie/internal/adapters/workflow"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// chooseExecutor selects the run executor declared by the configuration.
// "herdr", "herdr-core", and "herdr-app" drive real pi or Claude sessions;
// "orca" drives terminal sessions through Orca; "t3" drives T3 Code threads;
// anything else validated by the config loader means the deterministic fake
// executor.
func chooseExecutor(configSource *app.ConfigSource, store *sqlite.Store, workflows app.WorkflowSource, artifactsDir, configDir, socket, binaryPath string) app.RunExecutor {
	projects := configSource.Current()
	switch projects.Defaults.Executor {
	case domain.ExecutorHerdr:
		return herdrexecutor.NewExecutor(herdrexecutor.NewClient(), store, artifactsDir, projects, workflows, configDir, socket, binaryPath).WithConfigSource(configSource)
	case domain.ExecutorHerdrcore:
		return herdrcoreexecutor.NewExecutor(herdrcoreexecutor.NewClient(), store, artifactsDir, projects, workflows, configDir, socket, binaryPath).WithConfigSource(configSource)
	case domain.ExecutorHerdrapp:
		return herdrappexecutor.NewExecutor(store, artifactsDir, projects, workflows, configDir, socket, binaryPath).WithConfigSource(configSource)
	case domain.ExecutorOrca:
		return orcaexecutor.NewExecutor(orcaexecutor.NewClient(), store, artifactsDir, projects, workflows, configDir, socket, binaryPath).WithConfigSource(configSource)
	case domain.ExecutorT3:
		return t3executor.NewExecutor(t3executor.NewClient(), store, artifactsDir, projects, workflows, configDir, socket, binaryPath).WithConfigSource(configSource)
	default:
		return fakeexecutor.New(artifactsDir)
	}
}

// serviceHandle is one wired, listening Lassie service. It owns everything
// that needs an orderly shutdown.
type serviceHandle struct {
	api        *httpapi.Server
	uiServer   *http.Server
	scheduler  *app.RunScheduler
	store      *sqlite.Store
	listener   net.Listener
	uiListener net.Listener
	uiAddr     string
	socket     string
	pidFile    string
	serveErr   chan error
}

// startService wires every adapter, recovers interrupted runs, and starts
// listening. It is the whole composition root in one testable step.
func startService(paths runtimePaths) (*serviceHandle, error) {
	loaded, err := config.Load(paths.configPath)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	if err := os.MkdirAll(paths.dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.socket), 0o755); err != nil {
		return nil, fmt.Errorf("create runtime directory: %w", err)
	}
	if err := os.Remove(paths.socket); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("remove stale socket: %w", err)
	}
	listener, err := net.Listen("unix", paths.socket)
	if err != nil {
		return nil, fmt.Errorf("listen on %q: %w", paths.socket, err)
	}

	uiAddr := paths.uiAddr
	if uiAddr == "" {
		uiAddr = defaultUIAddr
	}
	uiListener, err := net.Listen("tcp", uiAddr)
	if err != nil {
		listener.Close()
		os.Remove(paths.socket)
		return nil, fmt.Errorf("listen on UI address %q: %w", uiAddr, err)
	}

	cleanupListeners := func() {
		uiListener.Close()
		listener.Close()
		os.Remove(paths.socket)
	}

	if err := writePIDFile(paths.pidFile); err != nil {
		cleanupListeners()
		return nil, fmt.Errorf("write pid file: %w", err)
	}

	store, err := sqlite.Open(context.Background(), paths.database)
	if err != nil {
		cleanupListeners()
		os.Remove(paths.pidFile)
		return nil, fmt.Errorf("open state database: %w", err)
	}

	gitClient := git.NewClient()
	workflows := workflow.NewDirectory(paths.workflowsDir)
	configSource := app.NewConfigSource(loaded)
	binaryPath, err := os.Executable()
	if err != nil {
		store.Close()
		cleanupListeners()
		os.Remove(paths.pidFile)
		return nil, fmt.Errorf("resolve lassie binary: %w", err)
	}
	executor := chooseExecutor(configSource, store, workflows, paths.artifacts, filepath.Dir(paths.configPath), paths.socket, binaryPath)
	spawner, _ := executor.(app.StepAgentSpawner)
	commander, _ := executor.(app.StepCommandRunner)
	messenger, _ := executor.(app.AgentMessenger)
	watcher, _ := executor.(app.StepWatcher)
	submitter := app.NewRunSubmitter(store, gitClient, workflows, loaded, paths.worktrees, nil).WithConfigSource(configSource).WithArtifactsDir(paths.artifacts)
	scheduler := app.NewRunScheduler(store, executor, loaded, paths.worktrees, nil)
	scheduler.SetConfigSource(configSource)
	scheduler.Hooks = app.ExecLifecycleHookRunner{}

	coordinatorService := app.NewCoordinatorService(store, workflows, loaded, paths.artifacts, spawner, commander, messenger, watcher)
	coordinatorService.SetConfigSource(configSource)
	coordinatorService.OnSettled = scheduler.ProcessQueued
	coordinatorService.Git = gitClient
	coordinatorService.Worktrees = paths.worktrees
	coordinatorService.Hooks = app.ExecLifecycleHookRunner{}
	if namer, ok := executor.(app.RunWorkspaceNamer); ok {
		coordinatorService.Workspaces = namer
	}
	if closer, ok := executor.(app.RunWorkspaceCloser); ok {
		coordinatorService.WorkspaceCloser = closer
	}
	if closer, ok := executor.(app.StepTabCloser); ok {
		coordinatorService.Tabs = closer
	}
	if fakeExecutor, ok := executor.(*fakeexecutor.Executor); ok {
		fakeExecutor.Coordinator = coordinatorService
	}

	ctx := context.Background()
	if err := scheduler.Reconcile(ctx); err != nil {
		store.Close()
		cleanupListeners()
		os.Remove(paths.pidFile)
		return nil, fmt.Errorf("reconcile interrupted runs: %w", err)
	}
	if err := scheduler.ProcessQueued(ctx); err != nil {
		store.Close()
		cleanupListeners()
		os.Remove(paths.pidFile)
		return nil, fmt.Errorf("process queued runs: %w", err)
	}

	reloader := app.NewConfigReloader(paths.configPath, config.Load, configSource, workflows, scheduler)
	workflowEditor := app.NewWorkflowEditor(workflows, configSource, reloader)
	projectStore := config.NewConfigStore(paths.configPath)
	projectEditor := app.NewProjectEditor(projectStore, configSource, reloader, workflows, store)

	api := httpapi.New(submitter, store, workflows, loaded, scheduler, coordinatorService)
	api.SetConfigSource(configSource)
	api.SetChat(app.ChatLauncher{
		LaunchArgs:       herdrexecutor.HarnessLaunchArgs,
		SystemPromptArgs: herdrexecutor.HarnessSystemPromptArgs,
		Binary:           binaryPath,
	})
	if attacher, ok := executor.(app.SessionAttacher); ok {
		api.SetSessionAttacher(attacher)
	}
	api.SetReloader(reloader)
	api.SetWorkflowEditor(workflowEditor)
	api.SetProjectEditor(projectEditor)
	api.SetEventFeed(store)
	api.SetArtifactsDir(paths.artifacts)
	uiServer := &http.Server{Handler: api.Handler()}
	serveErr := make(chan error, 2)
	go func() {
		serveErr <- api.Serve(listener)
	}()
	go func() {
		serveErr <- uiServer.Serve(uiListener)
	}()

	for {
		select {
		case err := <-serveErr:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				_ = uiServer.Close()
				_ = api.Shutdown(context.Background())
				store.Close()
				cleanupListeners()
				os.Remove(paths.pidFile)
				return nil, err
			}
		default:
			goto started
		}
	}
started:
	return &serviceHandle{
		api:        api,
		uiServer:   uiServer,
		scheduler:  scheduler,
		store:      store,
		listener:   listener,
		uiListener: uiListener,
		uiAddr:     uiListener.Addr().String(),
		socket:     paths.socket,
		pidFile:    paths.pidFile,
		serveErr:   serveErr,
	}, nil
}

// Stop drains the API, waits for running executions, closes storage, and
// removes the runtime files.
func (h *serviceHandle) Stop() error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.api.Shutdown(shutdownCtx); err != nil {
		log.Printf("drain API connections: %v", err)
	}
	if h.uiServer != nil {
		if err := h.uiServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("drain UI connections: %v", err)
		}
	}
	// A run's executor can outlive its settlement: a coordinator finishes
	// its summary turn after the ledger already recorded the outcome. The
	// drain waits politely, but never holds the shutdown hostage to a turn.
	drained := make(chan struct{})
	go func() {
		h.scheduler.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		log.Printf("drain timeout: a run's executor turn is still settling")
	}
	if err := h.store.Close(); err != nil {
		log.Printf("close state database: %v", err)
	}
	if err := h.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		log.Printf("close listener: %v", err)
	}
	if h.uiListener != nil {
		if err := h.uiListener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			log.Printf("close UI listener: %v", err)
		}
	}
	for _, path := range []string{h.socket, h.pidFile} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("remove %s: %v", path, err)
		}
	}
	return nil
}

// runServe runs the service in the foreground until the process is signaled.
func runServe(paths runtimePaths) error {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("lassie: ")

	handle, err := startService(paths)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Printf("serving on %s (data %s)", paths.socket, paths.dataDir)
	fmt.Printf("lassie ui listening on http://%s\n", handle.uiAddr)

	var serveErr error
	remaining := 2
	select {
	case serveErr = <-handle.serveErr:
		remaining--
	case <-ctx.Done():
		log.Printf("shutting down")
	}

	// Stop() drains both servers so each Serve goroutine returns its final error.
	handle.Stop()
	for i := 0; i < remaining; i++ {
		err := <-handle.serveErr
		if (serveErr == nil || errors.Is(serveErr, http.ErrServerClosed)) && err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	return nil
}

func writePIDFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)
}
