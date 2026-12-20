package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// startDaemonFn and stopDaemonFn are what `aswap serve --daemon` and
// --restart call. A test swaps them to check the order without starting
// a child process.
var (
	startDaemonFn = startDaemon
	stopDaemonFn  = stopDaemon
)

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
		if daemonRunning(d) {
			return 0, fmt.Errorf("already running (pid %d, http://%s); use --restart (or --stop) first", d.PID, d.Addr)
		}
		removeDaemon()
	}
	if other, ok := healthPID(addr); ok {
		return 0, fmt.Errorf("an aswap serve not started with --daemon already answers on %s (pid %d); stop it first", addr, other)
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

	// Wait until the child itself answers /healthz, so a port that is
	// already taken reads the same here as it does in the foreground. The
	// child listens before it builds its banner, so this is quick.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if !processAlive(pid) {
			return 0, fmt.Errorf("aswap serve exited right away:\n%s", tailLines(logPath(), 12))
		}
		if got, ok := healthPID(addr); ok && got == pid {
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
	if !daemonRunning(d) {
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

// daemonStatus prints what is running, if anything, and whether the
// proxy starts at login.
func daemonStatus() {
	defer fmt.Println("  " + autostartLine())
	d, ok := readDaemon()
	if !ok {
		fmt.Println("aswap serve: not running")
		return
	}
	if !daemonRunning(d) {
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

// daemonRunning reports whether the pid file still names the proxy. After
// a reboot or a hard kill the file outlives the daemon and its pid can
// belong to another program, which must never be signalled or reported
// as aswap.
func daemonRunning(d daemonInfo) bool {
	if processGone(d.PID) {
		return false
	}
	if got, ok := healthPID(d.Addr); ok && got == d.PID {
		return true
	}
	// Not answering (busy or hung): trust the pid only if the process is
	// an aswap serve.
	return isAswapServe(d.PID)
}

// isAswapServe reports whether pid runs `aswap serve`.
func isAswapServe(pid int) bool {
	out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 || !strings.Contains(filepath.Base(fields[0]), "aswap") {
		return false
	}
	return fields[1] == "serve" || fields[1] == "proxy"
}

// aswapOn reports whether addr answers as aswap, so the port is known not
// to be someone else's.
func aswapOn(addr string) bool {
	_, ok := healthPID(addr)
	return ok
}

// healthPID asks addr's /healthz which aswap process answers. ok is false
// when nothing answers or the server is not aswap; pid is 0 for an aswap
// too old to report it.
func healthPID(addr string) (pid int, ok bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, false
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Aswap") == "" {
		return 0, false
	}
	var body struct {
		PID int `json:"pid"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body)
	return body.PID, true
}

// restartServeFromWeb hands the port over to a fresh `aswap serve
// --restart` and lets this process shut down. Only a daemon child may
// do this: a foreground serve belongs to the terminal it runs in.
func restartServeFromWeb() error {
	if os.Getenv(daemonEnv) != "1" {
		return errors.New("this serve is not a background daemon; stop it (Ctrl-C) and start it again with `aswap serve --daemon` to pick up changes")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	child := exec.Command(exe, "serve", "--restart")
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return child.Start()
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
