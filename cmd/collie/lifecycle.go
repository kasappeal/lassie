package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kasappeal/Collie/internal/adapters/config"
)

// runUp starts the service. Without -d it runs in the foreground; with -d the
// same binary is spawned detached and the command returns once the service
// answers on its socket.
func runUp(paths runtimePaths, detached bool) error {
	if serviceRunning(paths.pidFile) {
		return fmt.Errorf("collie is already running (pid %s)", readPID(paths.pidFile))
	}

	// Fail before spawning anything when the setup itself is broken: a
	// missing or invalid configuration must surface here, not as a silent
	// child death in the log file.
	if _, err := config.Load(paths.configPath); err != nil {
		return fmt.Errorf("%w\ncreate the configuration at %s (see docs/configuration.md)", err, paths.configPath)
	}

	if !detached {
		return runServe(paths)
	}

	if err := os.MkdirAll(paths.dataDir, 0o755); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	logFile, err := os.OpenFile(paths.logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open service log: %w", err)
	}
	defer logFile.Close()

	cmd := exec.Command(os.Args[0], "serve")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start detached service: %w", err)
	}
	if err := cmd.Process.Release(); err != nil {
		return fmt.Errorf("release detached service: %w", err)
	}

	uiAddr := paths.uiAddr
	if uiAddr == "" {
		uiAddr = defaultUIAddr
	}
	if err := waitUntil(func() bool { return socketResponsive(paths.socket) && tcpResponsive(uiAddr) }, 5*time.Second); err != nil {
		return fmt.Errorf("service did not answer on %s in time; check %s", paths.socket, paths.logFile)
	}
	fmt.Printf("collie is up (pid %s, socket %s)\n", readPID(paths.pidFile), paths.socket)
	fmt.Printf("collie ui listening on http://%s\n", uiAddr)
	return nil
}

// runDown sends SIGTERM to the service and waits for the socket to disappear,
// escalating to SIGKILL if the drain takes too long.
func runDown(paths runtimePaths) error {
	pidText := readPID(paths.pidFile)
	if pidText == "" {
		return fmt.Errorf("collie is not running (no pid file at %s)", paths.pidFile)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(pidText))
	if err != nil {
		return fmt.Errorf("read pid file: %w", err)
	}

	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("signal pid %d: %w", pid, err)
		}
		os.Remove(paths.pidFile)
		return nil
	}

	if err := waitUntil(func() bool { return !processAlive(pid) }, 5*time.Second); err != nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	uiAddr := paths.uiAddr
	if uiAddr == "" {
		uiAddr = defaultUIAddr
	}
	if err := waitUntil(func() bool { return !socketResponsive(paths.socket) && !tcpResponsive(uiAddr) }, 5*time.Second); err != nil {
		return fmt.Errorf("socket %s or UI %s is still responsive after stopping pid %d", paths.socket, uiAddr, pid)
	}
	fmt.Println("collie is down")
	return nil
}

// runStatus reports whether the service answers on its socket. Exit code 1
// means down, which scripts can rely on.
func runStatus(paths runtimePaths) error {
	if socketResponsive(paths.socket) {
		pid := readPID(paths.pidFile)
		fmt.Printf("collie is up (pid %s, socket %s)\n", pid, paths.socket)
		return nil
	}
	fmt.Println("collie is down")
	return errSilent
}

func serviceRunning(pidFile string) bool {
	pidText := readPID(pidFile)
	if pidText == "" {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(pidText))
	if err != nil {
		return false
	}
	return processAlive(pid)
}

func readPID(path string) string {
	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(content))
}

func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// socketResponsive dials the Unix socket without touching the HTTP API.
func socketResponsive(socket string) bool {
	conn, err := net.DialTimeout("unix", socket, 500*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// tcpResponsive dials the TCP UI address to verify the embedded HTTP server is listening.
func tcpResponsive(addr string) bool {
	if addr == "" {
		return true
	}
	host, port, err := net.SplitHostPort(addr)
	if err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
		addr = net.JoinHostPort("127.0.0.1", port)
	}
	conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

var errSilent = errors.New("")

func waitUntil(done func() bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if done() {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("condition was not met within %s", timeout)
}
