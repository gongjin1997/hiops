//go:build testdbtpl

package testdbtpl

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hiops/internal/store"
)

var containerID = regexp.MustCompile("^[a-f0-9]{64}$")

const owner = "t1_owner"
const label = "hiops.testdbtpl.run"

// Pool owns a single disposable server. Close databases before closing the pool.
type Pool struct {
	root, socket, cid, run, digest string
	admin                          *sql.DB
	life                           sync.RWMutex
	closed                         bool
	slots                          chan struct{}
	template                       atomic.Pointer[identity]
}

func docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"--host", "unix:///var/run/docker.sock"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	if args[0] == "create" {
		cmd.Env = append(cmd.Env, "POSTGRES_PASSWORD="+store.UID())
	}
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("testdbtpl docker %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(output)), nil
}

func (p *Pool) checkContainer(ctx context.Context) error {
	if !containerID.MatchString(p.cid) {
		return errors.New("unconfirmed temporary container ID")
	}
	fmtArg := "{{.Id}}|{{index .Config.Labels \"" + label + "\"}}|{{.HostConfig.NetworkMode}}"
	actual, err := docker(ctx, "inspect", "--format", fmtArg, p.cid)
	if err != nil {
		return err
	}
	if actual != p.cid+"|"+p.run+"|none" {
		return errors.New("temporary container identity mismatch")
	}
	return nil
}

// Start creates its own network-disabled container and private Unix socket.
// Only the one-time provisioning command uses the image's bootstrap account.
// No host, port, SQL, database name or Docker registry is accepted from callers.
func Start(ctx context.Context, frozen []byte) (*Pool, error) {
	m, err := CheckManifest(frozen)
	if err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp("/tmp", "hiops-t1-")
	if err != nil {
		return nil, err
	}
	p := &Pool{root: root, socket: filepath.Join(root, "socket"), run: store.UID()[:16], digest: m.SHA256, slots: make(chan struct{}, 2)}
	start, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if err := p.start(start); err != nil {
		return nil, errors.Join(err, p.Close())
	}
	return p, nil
}

func (p *Pool) start(ctx context.Context) error {
	if err := os.Mkdir(p.socket, 0700); err != nil {
		return err
	}
	// Keep a private parent even if the image changes permissions on the socket directory.
	idPath := filepath.Join(p.root, "cid")
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		return errors.New("run the test tool as an unprivileged user")
	}
	_, err := docker(ctx, "create", "--pull=never", "--network=none", "--cidfile", idPath, "--label", label+"="+p.run,
		"--user", fmt.Sprintf("%d:%d", uid, gid),
		"--mount", "type=bind,src="+p.socket+",dst=/var/run/postgresql",
		"--tmpfs", fmt.Sprintf("/var/lib/postgresql/data:rw,size=2g,mode=0700,uid=%d,gid=%d", uid, gid),
		"-e", "POSTGRES_PASSWORD", "postgres:16", "-c", "listen_addresses=", "-c", "fsync=off", "-c", "log_min_error_statement=panic")
	id, readErr := os.ReadFile(idPath)
	p.cid = strings.TrimSpace(string(id))
	if err != nil || readErr != nil {
		return errors.Join(err, readErr)
	}
	if err = p.checkContainer(ctx); err != nil {
		return err
	}
	if _, err = docker(ctx, "start", p.cid); err != nil {
		return err
	}
	// The image also runs a transient postmaster during initdb. Wait for PID 1.
	for {
		comm, probeErr := docker(ctx, "exec", p.cid, "cat", "/proc/1/comm")
		if probeErr != nil {
			return probeErr
		}
		if comm == "postgres" {
			if _, err = docker(ctx, "exec", p.cid, "pg_isready", "-q", "-U", "postgres"); err == nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	_, err = docker(ctx, "exec", p.cid, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "postgres",
		"-c", "CREATE ROLE "+owner+" LOGIN CREATEDB NOSUPERUSER NOCREATEROLE NOREPLICATION NOBYPASSRLS")
	if err != nil {
		return err
	}
	p.admin, err = sql.Open("postgres", p.dsn("postgres"))
	if err != nil {
		return err
	}
	// A returned session is closed, even if explicit unlock fails.
	p.admin.SetMaxIdleConns(0)
	p.admin.SetMaxOpenConns(2)
	return p.admin.PingContext(ctx)
}

func (p *Pool) dsn(name string) string {
	u := url.URL{Scheme: "postgres", User: url.User(owner), Path: "/" + name}
	u.RawQuery = url.Values{"host": {p.socket}, "port": {"5432"}, "sslmode": {"disable"}, "connect_timeout": {"4"}, "search_path": {"public"}}.Encode()
	return u.String()
}

// Close only removes this container by its fully verified ID. Unidentified
// databases are never individually dropped, even on a failed build.
func (p *Pool) Close() error {
	p.life.Lock()
	defer p.life.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	var err error
	if active := len(p.slots); active != 0 {
		err = fmt.Errorf("closing the sandbox with %d outstanding test databases", active)
	}
	if p.admin != nil {
		if tpl := p.template.Load(); tpl != nil {
			err = errors.Join(err, p.drop(*tpl, false))
		}
		err = errors.Join(err, p.admin.Close())
	}
	if p.cid != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if e := p.checkContainer(ctx); e != nil {
			return errors.Join(err, e)
		}
		result, e := docker(ctx, "rm", "-fv", p.cid)
		if e != nil {
			return errors.Join(err, e)
		}
		if result != p.cid {
			return errors.Join(err, errors.New("container removal unconfirmed"))
		}
	}
	return errors.Join(err, os.RemoveAll(p.root))
}
