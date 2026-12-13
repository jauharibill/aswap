package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func tmpHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	return home
}

func TestDaemonPidFileRoundTrip(t *testing.T) {
	tmpHome(t)
	d := daemonInfo{PID: 4242, Addr: "127.0.0.1:8787", Started: "2026-12-13T08:00:00Z"}
	if err := writeDaemon(d); err != nil {
		t.Fatal(err)
	}
	got, ok := readDaemon()
	if !ok || got != d {
		t.Fatalf("readDaemon = %+v, %v", got, ok)
	}
	if mode, err := os.Stat(pidPath()); err != nil || mode.Mode().Perm() != 0o600 {
		t.Fatalf("pid file mode = %v, %v", mode.Mode().Perm(), err)
	}
	removeDaemon()
	if _, ok := readDaemon(); ok {
		t.Fatal("pid file survived removeDaemon")
	}
}

// fakeHealth answers /healthz the way aswap serve does, for pid.
func fakeHealth(t *testing.T, pid int) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Aswap", "1")
		fmt.Fprintf(w, `{"ok":true,"pid":%d}`, pid)
	}))
	t.Cleanup(ts.Close)
	return strings.TrimPrefix(ts.URL, "http://")
}

// closedAddr is an address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestStopDaemonKillsTheProcess(t *testing.T) {
	tmpHome(t)
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill() }()
	go func() { _ = child.Wait() }()
	addr := fakeHealth(t, child.Process.Pid)
	if err := writeDaemon(daemonInfo{PID: child.Process.Pid, Addr: addr}); err != nil {
		t.Fatal(err)
	}

	if err := stopDaemon(); err != nil {
		t.Fatalf("stopDaemon: %v", err)
	}
	if !processGone(child.Process.Pid) {
		t.Fatal("process is still running after stopDaemon")
	}
	if _, err := os.Stat(pidPath()); !os.IsNotExist(err) {
		t.Fatalf("pid file still there: %v", err)
	}
}

func TestStopDaemonClearsAStalePidFile(t *testing.T) {
	tmpHome(t)
	if err := writeDaemon(daemonInfo{PID: 999999, Addr: "127.0.0.1:8787"}); err != nil {
		t.Fatal(err)
	}
	if processAlive(999999) {
		t.Skip("pid 999999 exists on this machine")
	}
	if err := stopDaemon(); err != nil {
		t.Fatalf("stopDaemon: %v", err)
	}
	if _, err := os.Stat(pidPath()); !os.IsNotExist(err) {
		t.Fatalf("stale pid file still there: %v", err)
	}
}

func TestDaemonChildRemovesPidFileOnExit(t *testing.T) {
	tmpHome(t)
	if err := writeDaemon(daemonInfo{PID: os.Getpid(), Addr: "127.0.0.1:8787"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(daemonEnv, "1")
	removeDaemonOnExit()
	if _, err := os.Stat(pidPath()); !os.IsNotExist(err) {
		t.Fatalf("pid file still there: %v", err)
	}
}

func TestAswapOnTellsAswapFromAnotherServer(t *testing.T) {
	ours := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Aswap", "1")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ours.Close()
	if !aswapOn(strings.TrimPrefix(ours.URL, "http://")) {
		t.Fatal("aswapOn missed an aswap server")
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer other.Close()
	if aswapOn(strings.TrimPrefix(other.URL, "http://")) {
		t.Fatal("aswapOn accepted a server that is not aswap")
	}
}

// A pid file that outlived its daemon can name a pid the OS gave to
// another program: --stop must not signal it and --daemon must not
// refuse to start because of it.
func TestStaleDaemonPidOfAnotherProgramIsLeftAlone(t *testing.T) {
	tmpHome(t)
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill() }()
	d := daemonInfo{PID: other.Process.Pid, Addr: closedAddr(t)}
	if err := writeDaemon(d); err != nil {
		t.Fatal(err)
	}
	if daemonRunning(d) {
		t.Fatal("daemonRunning trusted a pid that is not aswap serve")
	}
	if err := stopDaemon(); err != nil {
		t.Fatalf("stopDaemon: %v", err)
	}
	if !processAlive(other.Process.Pid) {
		t.Fatal("stopDaemon signalled a process that is not aswap serve")
	}
	if _, err := os.Stat(pidPath()); !os.IsNotExist(err) {
		t.Fatalf("stale pid file still there: %v", err)
	}
}

// Another aswap serve answering the port must stop --daemon before it
// starts a child that would only fail to bind.
func TestStartDaemonRefusesAPortAnotherAswapAnswers(t *testing.T) {
	tmpHome(t)
	addr := fakeHealth(t, 4242)
	_, err := startDaemon(addr, nil)
	if err == nil || !strings.Contains(err.Error(), "pid 4242") {
		t.Fatalf("startDaemon = %v, want a refusal naming pid 4242", err)
	}
	if _, err := os.Stat(pidPath()); !os.IsNotExist(err) {
		t.Fatalf("pid file written: %v", err)
	}
}

func TestHealthPIDReadsThePid(t *testing.T) {
	if pid, ok := healthPID(fakeHealth(t, 777)); !ok || pid != 777 {
		t.Fatalf("healthPID = %d, %v", pid, ok)
	}
	if _, ok := healthPID(closedAddr(t)); ok {
		t.Fatal("healthPID answered for a closed port")
	}
}

func TestServeRestartStopsThenStarts(t *testing.T) {
	tmpHome(t)
	var order []string
	var gotAddr string
	var gotArgs []string
	oldStart, oldStop := startDaemonFn, stopDaemonFn
	t.Cleanup(func() { startDaemonFn, stopDaemonFn = oldStart, oldStop })
	stopDaemonFn = func() error {
		order = append(order, "stop")
		return nil
	}
	startDaemonFn = func(addr string, args []string) (int, error) {
		order = append(order, "start")
		gotAddr, gotArgs = addr, args
		return 4242, nil
	}

	out := captureStdout(t, func() {
		if rc, err := cmdServe(defaultConfig(), []string{"--restart", "--addr", "127.0.0.1:9999", "--verbose"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if strings.Join(order, ",") != "stop,start" {
		t.Fatalf("order = %v, want the old one stopped before the new one starts", order)
	}
	if gotAddr != "127.0.0.1:9999" {
		t.Fatalf("addr = %q", gotAddr)
	}
	// --restart itself is not a flag the child understands.
	if strings.Join(gotArgs, " ") != "--addr 127.0.0.1:9999 --verbose" {
		t.Fatalf("child args = %v", gotArgs)
	}
	if !strings.Contains(out, "started in the background") || !strings.Contains(out, "4242") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestServeRestartReportsFailures(t *testing.T) {
	tmpHome(t)
	oldStart, oldStop := startDaemonFn, stopDaemonFn
	t.Cleanup(func() { startDaemonFn, stopDaemonFn = oldStart, oldStop })

	stopDaemonFn = func() error { return fmt.Errorf("cannot stop") }
	if rc, err := cmdServe(defaultConfig(), []string{"--restart"}); err == nil || rc == 0 ||
		!strings.Contains(err.Error(), "cannot stop") {
		t.Fatalf("rc=%d err=%v", rc, err)
	}

	stopDaemonFn = func() error { return nil }
	startDaemonFn = func(string, []string) (int, error) { return 0, fmt.Errorf("cannot start") }
	if rc, err := cmdServe(defaultConfig(), []string{"--restart"}); err == nil || rc == 0 ||
		!strings.Contains(err.Error(), "cannot start") {
		t.Fatalf("rc=%d err=%v", rc, err)
	}
}

func TestServeRestartKeepsTheRunningAddress(t *testing.T) {
	tmpHome(t)
	if err := writeDaemon(daemonInfo{PID: 4242, Addr: "127.0.0.1:9001"}); err != nil {
		t.Fatal(err)
	}
	oldStart, oldStop := startDaemonFn, stopDaemonFn
	t.Cleanup(func() { startDaemonFn, stopDaemonFn = oldStart, oldStop })
	stopDaemonFn = func() error { return nil }
	var gotAddr string
	startDaemonFn = func(addr string, args []string) (int, error) {
		gotAddr = addr
		return 1, nil
	}
	captureStdout(t, func() {
		if rc, err := cmdServe(defaultConfig(), []string{"--restart"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if gotAddr != "127.0.0.1:9001" {
		t.Fatalf("addr = %q, want the address the running daemon used", gotAddr)
	}
}
