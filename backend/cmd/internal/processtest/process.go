//go:build integration

package processtest

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/testutil"
)

// Check exercises the real signal handler and exit code in a separate process.
func Check(t *testing.T, start func(string)) {
	if os.Getenv("REPOORBIT_PROCESS_CHILD") == "1" {
		start(os.Getenv("API_ADDR"))
		return
	}
	url, _ := testutil.Database(t)
	l, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	addr := l.Addr().String()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProcess$")
		cmd.Env = append(os.Environ(), "REPOORBIT_PROCESS_CHILD=1", "API_ADDR="+addr, "METRICS_ADDR=", "GITHUB_CLIENT_ID=", "GITHUB_CLIENT_SECRET=", "DATABASE_URL="+url)
		return cmd
	}
	// Use the reserved port as a stalled PostgreSQL endpoint to signal during startup.
	startup := child()
	startup.Env = append(startup.Env, "DATABASE_URL=postgres://test:test@"+addr+"/test?sslmode=disable")
	var startupLog bytes.Buffer
	startup.Stdout, startup.Stderr = &startupLog, &startupLog
	if err := startup.Start(); err != nil {
		t.Fatal(err)
	}
	if err := l.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := startup.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := startup.Wait(); err != nil {
		t.Fatalf("startup SIGTERM: %v %s", err, startupLog.String())
	}

	out, err := child().CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(out, []byte("listener_error")) {
		t.Fatalf("occupied port: %v %s", err, out)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := child()
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("exited before ready: %v %s", err, log.String())
		case <-tick.C:
			conn, err := net.DialTimeout("tcp", addr, time.Second)
			if err != nil {
				continue
			}
			conn.Close()
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("SIGTERM: %v %s", err, log.String())
			}
			return
		}
	}
}
