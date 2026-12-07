package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

func uaProfileACL(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.CommandContext(ctx, "/bin/ls", "-lde", path)
	case "linux":
		command = exec.CommandContext(ctx, "/usr/bin/getfacl", "-cp", "--", path)
	default:
		return errors.New("operator ACL inspection unsupported")
	}
	command.Env = []string{"LC_ALL=C", "LANG=C", "PATH=/usr/bin:/bin"}
	output := &uaACLBoundedOutput{}
	command.Stdout = output
	e := command.Run()
	raw := output.Bytes()
	if e != nil {
		return errors.New("operator ACL inspection unavailable")
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if runtime.GOOS == "darwin" {
		if len(lines) != 1 {
			return errors.New("operator extended ACL rejected")
		}
		return nil
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "user::") && !strings.HasPrefix(line, "group::") && !strings.HasPrefix(line, "other::") {
			return errors.New("operator extended ACL rejected")
		}
	}
	return nil
}

type uaACLBoundedOutput struct{ bytes.Buffer }

func (b *uaACLBoundedOutput) Write(v []byte) (int, error) {
	if b.Len()+len(v) > 16384 {
		return 0, errors.New("ACL output budget exceeded")
	}
	return b.Buffer.Write(v)
}
