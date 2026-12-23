package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// sshJoin 登录一台机器，传上节点程序，执行接入。
type sshJoin struct {
	address, user, password, key string
	server, token, pin           string
	bins                         map[string]binary
}

func (j *sshJoin) do(ctx context.Context) (string, error) {
	var auth []ssh.AuthMethod
	if j.key != "" {
		signer, err := ssh.ParsePrivateKey([]byte(j.key))
		var locked *ssh.PassphraseMissingError
		if errors.As(err, &locked) {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(j.key), []byte(j.password))
		}
		if err != nil {
			return "", errors.New("私钥读不了，或者私钥的密码不对")
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if j.password != "" {
		auth = append(auth, ssh.Password(j.password), ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = j.password
			}
			return answers, nil
		}))
	}
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", j.address)
	if err != nil {
		return "", fmt.Errorf("连不上 %s，检查地址、端口和防火墙", j.address)
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })() // 超时就断开，下面的调用随之返回
	config := &ssh.ClientConfig{User: j.user, Auth: auth, Timeout: 15 * time.Second,
		HostKeyCallback: ssh.InsecureIgnoreHostKey()} // 第一次连，没有可以对照的指纹；页面上写明了
	c, chans, reqs, err := ssh.NewClientConn(conn, j.address, config)
	if err != nil {
		if strings.Contains(err.Error(), "unable to authenticate") {
			return "", errors.New("用户名、密码或私钥不对，或者这台机器不允许这样登录")
		}
		return "", fmt.Errorf("SSH 登录失败：%w", err)
	}
	client := ssh.NewClient(c, chans, reqs)
	defer client.Close()

	machine, err := run(client, "uname -s -m", nil)
	if err != nil {
		return "", err
	}
	arch := map[string]string{"Linux x86_64": "amd64", "Linux aarch64": "arm64", "Linux arm64": "arm64"}[strings.TrimSpace(machine)]
	if arch == "" {
		return "", fmt.Errorf("不支持这种机器：%s", strings.TrimSpace(machine))
	}
	bin, ok := j.bins[arch]
	if !ok {
		return "", errors.New(noBinary(arch))
	}
	f, err := os.Open(bin.path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	tmp, err := run(client, pickTemp+`cat >"$tmp" && echo "$tmp"`, f)
	if err != nil {
		return "", fmt.Errorf("传节点程序失败：%w", err)
	}
	tmp = strings.TrimSpace(tmp)
	// 口令从标准输入给，不出现在机器的进程列表里。
	join := fmt.Sprintf(`%s agent join --server %s --pin %s --token - ; code=$?; rm -f %s; exit $code`, tmp, quote(j.server), quote(j.pin), tmp)
	input := j.token + "\n"
	if j.user != "root" {
		join = "sudo -S -p '' sh -c " + quote(join)
		// sudo 不要密码的机器不会去读密码，多给一行会被当成口令。
		if _, err := run(client, "sudo -n true", nil); err != nil {
			input = j.password + "\n" + input
		}
	}
	return run(client, join, strings.NewReader(input))
}

func run(c *ssh.Client, command string, in io.Reader) (string, error) {
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	var out, bad bytes.Buffer
	s.Stdin, s.Stdout, s.Stderr = in, &out, &bad
	if err := s.Run(command); err != nil {
		text := strings.TrimSpace(bad.String())
		if text == "" {
			text = strings.TrimSpace(out.String())
		}
		if text == "" {
			text = err.Error()
		}
		return "", errors.New(text)
	}
	return out.String(), nil
}

// quote 给 shell 用的单引号写法。
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func noBinary(arch string) string {
	return fmt.Sprintf("平台上没有 %s 的节点程序。把发布包里的 hiops-linux-%s 放到平台程序旁边，重启平台再试", arch, arch)
}
