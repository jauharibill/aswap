package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

// daemonEnv marks the child process `aswap serve --daemon` starts, so it
// removes the pid file when it stops.
const daemonEnv = "ASWAP_SERVE_DAEMON"

func pidPath() string { return filepath.Join(config.Home(), "serve.pid") }
func logPath() string { return filepath.Join(config.Home(), "serve.log") }

// daemonInfo is what serve.pid holds while the proxy runs.
type daemonInfo struct {
	PID     int    `json:"pid"`
	Addr    string `json:"addr"`
	Started string `json:"started"`
}

func readDaemon() (daemonInfo, bool) {
	var d daemonInfo
	b, err := os.ReadFile(pidPath())
	if err != nil {
		return d, false
	}
	if json.Unmarshal(b, &d) != nil || d.PID <= 0 {
		return d, false
	}
	return d, true
}

func writeDaemon(d daemonInfo) error {
	if err := os.MkdirAll(config.Home(), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return os.WriteFile(pidPath(), append(b, '\n'), 0o600)
}

func removeDaemon() { _ = os.Remove(pidPath()) }

// processAlive reports whether pid is a running process.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// processGone is processAlive plus zombies: a process that has exited
// but not been reaped still answers signal 0.
func processGone(pid int) bool {
	if !processAlive(pid) {
		return true
	}
	out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

// removeDaemonOnExit keeps the pid file honest when the daemon child
// stops. A foreground serve never writes one.
func removeDaemonOnExit() {
	if os.Getenv(daemonEnv) == "1" {
		removeDaemon()
	}
}

// startDaemon re-runs `aswap serve` in its own session, detached from
// this terminal, logging to ~/.aswap/serve.log.
func startDaemon(addr string, args []string) (int, error) {
	if d, ok := readDaemon(); ok {
		if processAlive(d.PID) {
			return 0, fmt.Errorf("already running (pid %d, http://%s); use --stop first", d.PID, d.Addr)
		}
		removeDaemon()
	}
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(config.Home(), 0o700); err != nil {
		return 0, err
	}
	logf, err := os.OpenFile(logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer logf.Close()
	fmt.Fprintf(logf, "\n--- aswap serve started %s\n", time.Now().Format(time.RFC1123))

	child := exec.Command(exe, append([]string{"serve"}, args...)...)
	child.Stdin = nil
	child.Stdout = logf
	child.Stderr = logf
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	child.Env = append(os.Environ(), daemonEnv+"=1")
	if err := child.Start(); err != nil {
		return 0, err
	}
	pid := child.Process.Pid
	// Reap the child if it dies early; a successful start leaves it in
	// its own session, where it outlives this process.
	go func() { _ = child.Wait() }()

	// Wait until the child is serving, so a port that is already taken
	// reads the same here as it does in the foreground: the child builds
	// its banner (one API call) before it listens.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if !processAlive(pid) {
			return 0, fmt.Errorf("aswap serve exited right away:\n%s", tailLines(logPath(), 12))
		}
		if aswapOn(addr) {
			time.Sleep(50 * time.Millisecond)
			if processAlive(pid) {
				break
			}
			return 0, fmt.Errorf("aswap serve exited right away:\n%s", tailLines(logPath(), 12))
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGTERM)
			return 0, fmt.Errorf("aswap serve never listened on %s:\n%s", addr, tailLines(logPath(), 12))
		}
		time.Sleep(100 * time.Millisecond)
	}
	d := daemonInfo{PID: pid, Addr: addr, Started: time.Now().Format(time.RFC3339)}
	if err := writeDaemon(d); err != nil {
		return pid, err
	}
	return pid, nil
}

// stopDaemon asks the running proxy to shut down and waits for it.
func stopDaemon() error {
	d, ok := readDaemon()
	if !ok {
		fmt.Println("aswap serve: not running")
		return nil
	}
	if processGone(d.PID) {
		removeDaemon()
		fmt.Println("aswap serve: not running (removed a stale pid file)")
		return nil
	}
	if err := syscall.Kill(d.PID, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop pid %d: %w", d.PID, err)
	}
	for i := 0; i < 100; i++ {
		if processGone(d.PID) {
			removeDaemon()
			fmt.Printf("aswap serve: stopped (pid %d)\n", d.PID)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("pid %d did not stop within 10s", d.PID)
}

// daemonStatus prints what is running, if anything.
func daemonStatus() {
	d, ok := readDaemon()
	if !ok {
		fmt.Println("aswap serve: not running")
		return
	}
	if processGone(d.PID) {
		removeDaemon()
		fmt.Println("aswap serve: not running (removed a stale pid file)")
		return
	}
	started := d.Started
	if t, err := time.Parse(time.RFC3339, d.Started); err == nil {
		started = t.Local().Format("Mon 15:04")
	}
	health := "not answering"
	if aswapOn(d.Addr) {
		health = "ok"
	}
	fmt.Printf("aswap serve: running\n  pid    %d\n  url    http://%s\n  since  %s\n  health %s\n  log    %s\n",
		d.PID, d.Addr, started, health, shortenHomePath(logPath()))
}

// aswapOn reports whether addr answers as aswap, so the parent knows the
// child is really serving and the port is not someone else's.
func aswapOn(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && resp.Header.Get("X-Aswap") != ""
}

// tailLines is the last n lines of path, for a startup failure.
func tailLines(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func shortenHomePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if rest, ok := strings.CutPrefix(p, home); ok {
			return "~" + rest
		}
	}
	return p
}
