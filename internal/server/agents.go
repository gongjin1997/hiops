package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/core"
	"hiops/internal/proto"
)

const pollWait = 25 * time.Second

// agent 注册节点程序用的接口。
func (s *Server) agent(pattern string, f func(http.ResponseWriter, *http.Request) error) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if err := f(w, r); err != nil && r.Context().Err() == nil {
			fail(w, err)
		}
	})
}

func readBody(w http.ResponseWriter, r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(v); err != nil {
		return core.Bad("请求内容不对：%v", err)
	}
	return nil
}

// joinScript 是接入命令下载的脚本，平台地址就用机器访问到它时的地址。
func (s *Server) joinScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	token := r.PathValue("token")
	if _, _, err := s.core.CheckJoin(token); err != nil {
		// 命令是直接交给 sh 执行的，出错也要是一段能把话说清楚的脚本。
		fmt.Fprintf(w, "echo %s >&2\nexit 1\n", quote(err.Error()))
		return
	}
	scheme := "http"
	if s.opts.Secure {
		scheme = "https"
	}
	io.WriteString(w, strings.NewReplacer("@SERVER@", quote(scheme+"://"+r.Host), "@TOKEN@", quote(token), "@PIN@", s.opts.Pin).Replace(joinShell))
}

// pickTemp 找个能放临时程序的地方，路径在 $tmp 里：有的机器 /tmp 不让执行程序。
const pickTemp = `
  tmp=
  for dir in "${TMPDIR:-/tmp}" /var/tmp /opt "$HOME"; do
    tmp=$(mktemp "$dir/hiops.XXXXXX" 2>/dev/null) || continue
    printf '#!/bin/sh\n' >"$tmp" && chmod 700 "$tmp" && "$tmp" 2>/dev/null && break
    rm -f "$tmp"
    tmp=
  done
  [ -n "$tmp" ] || { echo "/tmp、/var/tmp、/opt 和主目录都不能放临时程序" >&2; exit 1; }
`

// 整段放在函数里，最后一行才调用：下载到一半断了也不会执行半截脚本。
const joinShell = `#!/bin/sh
# 把这台机器接入运维平台。节点程序装在 /opt/hiops-agent，只往平台连，不开端口。
set -eu

join() {
  server=@SERVER@
  token=@TOKEN@
  pin=@PIN@
  case "$(uname -s)-$(uname -m)" in
    Linux-x86_64 | Linux-amd64) arch=amd64 ;;
    Linux-aarch64 | Linux-arm64) arch=arm64 ;;
    *) echo "不支持这种机器：$(uname -s) $(uname -m)" >&2; exit 1 ;;
  esac
  # 平台在内网，不走机器上设的代理
  unset http_proxy https_proxy all_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY
  umask 077
` + pickTemp + `
  trap 'rm -f "$tmp"' EXIT
  echo "下载节点程序……"
  if command -v curl >/dev/null 2>&1; then
    code=$(curl -ksS --noproxy '*' -o "$tmp" -w '%{http_code}' "$server/agent/bin/$arch")
    [ "$code" = 200 ] || { cat "$tmp" >&2; exit 1; }
  else
    wget --no-check-certificate -qO "$tmp" "$server/agent/bin/$arch" || { echo "下载失败：$server/agent/bin/$arch" >&2; exit 1; }
  fi
  # 不是 root 就用 sudo，要密码时它自己会问
  as=
  if [ "$(id -u)" != 0 ] && command -v sudo >/dev/null 2>&1; then as=sudo; fi
  printf '%s\n' "$token" | $as "$tmp" agent join --server "$server" --pin "$pin" --token - "$@"
}

join "$@"
`

func (s *Server) agentBinary(w http.ResponseWriter, r *http.Request) {
	arch := r.PathValue("arch")
	bin, ok := s.bins[arch]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, noBinary(arch)+"\n")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, bin.path)
}

func (s *Server) agentJoin(w http.ResponseWriter, r *http.Request) error {
	var in proto.Join
	if err := readBody(w, r, &in); err != nil {
		return err
	}
	out, err := s.core.Join(in)
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, out)
	return nil
}

// agentPoll 有活就马上回，没有就等一会儿：派活几乎没有延迟，也不用频繁来问。
func (s *Server) agentPoll(w http.ResponseWriter, r *http.Request) error {
	h, err := s.core.HostBy(r.Header.Get(proto.Header))
	if err != nil {
		return err
	}
	var in proto.Poll
	if err := readBody(w, r, &in); err != nil {
		return err
	}
	if err := s.core.Seen(h, in.Facts); err != nil {
		return err
	}
	h.Facts = in.Facts
	timeout := time.NewTimer(pollWait)
	defer timeout.Stop()
	for {
		wake := s.core.Wait() // 先拿到信号再查，中间来的活不会漏
		if bin := s.bins[in.Facts.Arch]; len(in.Known) == 0 && in.Sum != "" && bin.sum != "" && in.Sum != bin.sum {
			reply(w, http.StatusOK, proto.PollReply{Update: bin.sum})
			return nil
		}
		task, cancel, err := s.core.Claim(h, in.Known)
		if err != nil {
			return err
		}
		if task != nil || len(cancel) > 0 || in.Hello {
			reply(w, http.StatusOK, proto.PollReply{Task: task, Cancel: cancel})
			return nil
		}
		select {
		case <-wake:
			// 等的时候可能被删了，别再给它派活。
			if _, err := s.core.HostBy(r.Header.Get(proto.Header)); err != nil {
				return err
			}
		case <-timeout.C:
			reply(w, http.StatusOK, proto.PollReply{})
			return nil
		case <-r.Context().Done():
			return nil
		}
	}
}

func (s *Server) agentLog(w http.ResponseWriter, r *http.Request) error {
	h, id, err := s.taskOf(r)
	if err != nil {
		return err
	}
	attempt, err1 := strconv.Atoi(r.URL.Query().Get("attempt"))
	at, err2 := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	if err1 != nil || err2 != nil {
		return core.Bad("attempt 或 at 不对")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		return core.Bad("日志没收全：%v", err)
	}
	next, err := s.core.AppendLog(h, id, attempt, at, data)
	if err != nil {
		return err
	}
	fmt.Fprint(w, next)
	return nil
}

func (s *Server) agentDone(w http.ResponseWriter, r *http.Request) error {
	h, id, err := s.taskOf(r)
	if err != nil {
		return err
	}
	var in proto.Result
	if err := readBody(w, r, &in); err != nil {
		return err
	}
	if err := s.core.Finish(h, id, in); err != nil {
		return err
	}
	reply(w, http.StatusOK, nil)
	return nil
}

func (s *Server) taskOf(r *http.Request) (*core.Host, int64, error) {
	h, err := s.core.HostBy(r.Header.Get(proto.Header))
	if err != nil {
		return nil, 0, err
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, 0, core.Bad("编号不对")
	}
	return h, id, nil
}

func (s *Server) agentFile(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.core.HostBy(r.Header.Get(proto.Header)); err != nil {
		return err
	}
	file, ok := s.core.Blob(r.PathValue("sum"))
	if !ok {
		return core.Bad("文件编号不对")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, file)
	return nil
}
