package stage

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Rsync moves cache directories through `ssh <host> docker exec -i <container>`.
// Files stay owned by the container. The builder's flock and this client's flock
// take the same lock files, so a remote compile and a laptop stage do not overlap.
type Rsync struct {
	SSH       string
	Container string
}

var safeName = regexp.MustCompile(`^[A-Za-z0-9_.:@-]+$`)

func (r Rsync) check() error {
	if !safeName.MatchString(r.SSH) || !safeName.MatchString(r.Container) {
		return fmt.Errorf("ssh host or container name is not safe to pass to a shell")
	}
	return nil
}

// Probe reports whether the container can be reached.
func (r Rsync) Probe() error {
	if err := r.check(); err != nil {
		return err
	}
	cmd := r.exec(fmt.Sprintf("docker exec %s true", shQuote(r.Container)))
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			return fmt.Errorf("builder unreachable: %w", err)
		}
		return fmt.Errorf("builder unreachable: %s", msg)
	}
	return nil
}

// Lock holds the named flock inside the container until unlock is called.
func (r Rsync) Lock(name string) (func(), error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	if !regexp.MustCompile(`^[a-z0-9-]+$`).MatchString(name) {
		return nil, fmt.Errorf("bad lock name %q", name)
	}
	lockDir := "/var/cache/co/snapshots/locks"
	if err := r.Mkdir(lockDir); err != nil {
		return nil, err
	}
	path := lockDir + "/" + name
	cmd := r.exec(fmt.Sprintf("docker exec -i %s flock %s sh -c 'echo ready; cat'", shQuote(r.Container), shQuote(path)))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "ready\n" {
		stdin.Close()
		_ = cmd.Wait()
		msg := strings.TrimSpace(errb.String())
		if msg == "" && err != nil {
			msg = err.Error()
		}
		return nil, fmt.Errorf("lock %s: %q %s", name, line, msg)
	}
	return func() {
		stdin.Close()
		cmd.Wait()
	}, nil
}

// Pull copies the remote directory onto local. An empty remote leaves local as it is.
// --delete is not used: a local cache that has not been uploaded yet must survive the pull.
// label is the line the user watches, such as "pull cargo registry".
func (r Rsync) Pull(label, remote, local string) error {
	if err := os.MkdirAll(local, 0o755); err != nil {
		return err
	}
	live := startLive(label)
	if err := r.Mkdir(remote); err != nil {
		live.abort()
		return err
	}
	return r.run(live, "snapshot:"+remote+"/", local+"/")
}

// Push makes remote match local, including deletions.
func (r Rsync) Push(label, local, remote string) error {
	info, err := os.Stat(local)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", local)
	}
	live := startLive(label)
	if err := r.Mkdir(remote); err != nil {
		live.abort()
		return err
	}
	return r.run(live, "--delete", local+"/", "snapshot:"+remote+"/")
}

// Read returns a remote file. A missing file is an error; callers treat that as "no tag yet".
func (r Rsync) Read(remote string) ([]byte, error) {
	cmd := r.exec(fmt.Sprintf("docker exec %s cat %s", shQuote(r.Container), shQuote(remote)))
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Write replaces a remote file.
func (r Rsync) Write(remote string, data []byte) error {
	if err := r.Mkdir(filepath.Dir(remote)); err != nil {
		return err
	}
	cmd := r.exec(fmt.Sprintf("docker exec -i %s tee %s", shQuote(r.Container), shQuote(remote)))
	cmd.Stdin = bytes.NewReader(data)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("write %s: %s", remote, strings.TrimSpace(errb.String()))
	}
	return nil
}

func (r Rsync) Mkdir(remote string) error {
	return r.runRemote(fmt.Sprintf("docker exec %s mkdir -p %s", shQuote(r.Container), shQuote(remote)))
}

func (r Rsync) runRemote(command string) error {
	cmd := r.exec(command)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			return err
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (r Rsync) exec(command string) *exec.Cmd {
	return exec.Command("ssh",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=15",
		"-o", "ServerAliveInterval=30",
		"-o", "ServerAliveCountMax=10",
		r.SSH, command)
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const rsyncAttempts = 4

func (r Rsync) run(live *live, args ...string) error {
	rsh, err := r.rsh()
	if err != nil {
		live.abort()
		return err
	}
	// The host token is discarded by the rsh script. The path is what the container rsync sees.
	// progress2 is parsed and drawn as one meter. The raw stream stays off the
	// terminal, including the stats dump, so a large tree cannot scroll the screen.
	// --partial keeps a file that was cut off, so a later attempt continues it.
	argv := append([]string{"-a", "--partial", "--info=progress2,name0,stats0", "--outbuf=N", "-e", rsh}, args...)
	var errb bytes.Buffer
	var last error
	for attempt := 1; attempt <= rsyncAttempts; attempt++ {
		errb.Reset()
		last = drive(argv, live, &errb)
		if last == nil {
			live.success()
			return nil
		}
		if attempt == rsyncAttempts || !transientRsync(last) {
			break
		}
		live.setNote(fmt.Sprintf("connection dropped, resuming (%d/%d)", attempt, rsyncAttempts))
		time.Sleep(time.Duration(attempt) * 2 * time.Second)
		live.setNote("")
	}
	live.abort()
	if msg := clipErr(errb.String()); msg != "" {
		return fmt.Errorf("rsync: %s", msg)
	}
	return fmt.Errorf("rsync: %w", last)
}

// transientRsync reports a dropped ssh or rsync stream. Those leave a
// --partial file behind, so the same command can continue. Permission,
// disk, and vanished-file errors stay fatal.
func transientRsync(err error) bool {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 10, 12, 30, 35, 255:
			return true
		}
	}
	return false
}

func (r Rsync) rsh() (string, error) {
	if err := r.check(); err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".cache", "co")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "rsync-rsh")
	body := "#!/bin/sh\nshift\nexec ssh -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=30 -o ServerAliveCountMax=10 " + r.SSH + " docker exec -i " + r.Container + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		return "", err
	}
	return path, nil
}
