// Finite guard for distroless jobs containers; never changes the persisted deadline.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func run(args []string, expires string) int {
	deadline, e := strconv.ParseInt(expires, 10, 64)
	if e != nil || len(args) < 1 || time.Now().Unix() >= deadline {
		return 78
	}
	command := exec.Command(args[0], args[1:]...)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	command.Stdin = os.Stdin
	if e = command.Start(); e != nil {
		fmt.Fprintln(os.Stderr, "finite process unavailable")
		return 1
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	timer := time.NewTimer(time.Until(time.Unix(deadline, 0)))
	defer timer.Stop()
	code := 0
	select {
	case e = <-done:
		if e != nil {
			if exit, ok := e.(*exec.ExitError); ok {
				return exit.ExitCode()
			}
			return 1
		}
		return 0
	case <-timer.C:
		code = 78
	case <-signals:
	}
	_ = command.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = command.Process.Kill()
		<-done
	}
	return code
}

func main() { os.Exit(run(os.Args[1:], os.Getenv("JOBS_EXPIRES_AT"))) }
