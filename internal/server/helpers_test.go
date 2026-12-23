package server

import (
	"errors"
	"io"
	"os"
	"os/exec"

	"golang.org/x/crypto/ssh"

	"hiops/internal/pack"
)

func build(dir string, w io.Writer) error {
	_, err := pack.Write(dir, w)
	return err
}

func runShell(command, path string, ch ssh.Channel) int {
	cmd := exec.Command("sh", "-c", command)
	if path != "" {
		cmd.Env = append(os.Environ(), "PATH="+path)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return 0
}
