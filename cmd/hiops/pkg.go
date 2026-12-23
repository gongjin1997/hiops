package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hiops/internal/pack"
)

func pkgCheck(args []string) error {
	var path string
	if err := parse(flag.NewFlagSet("pkg check", flag.ContinueOnError), args, &path); err != nil {
		return err
	}
	if path == "" {
		path = "."
	}
	s, err := pack.Load(path)
	if err != nil {
		return err
	}
	fmt.Printf("✓ %s %s（%s）：%d 种机器，%d 个参数，安装 %d 步，升级 %d 步，检查 %d 步，卸载 %d 步，%d 个输出\n",
		s.Title, s.Version, s.Name, len(s.Hosts), len(s.Params), len(s.Install), len(s.Upgrade), len(s.Check), len(s.Uninstall), len(s.Outputs))
	for _, tip := range tips(s) {
		fmt.Println("  建议：" + tip)
	}
	return nil
}

// tips 不算错，但写上更好用。
func tips(s *pack.Spec) []string {
	var out []string
	if len(s.Check) == 0 {
		out = append(out, "没写 check，装完不知道服务是不是真的起来了")
	}
	if len(s.Uninstall) == 0 {
		out = append(out, "没写 uninstall，卸载时只会删掉下发的文件，服务还在跑")
	}
	if len(s.Outputs) == 0 {
		out = append(out, "没写 outputs，装完不显示访问地址，别的安装包也取不到")
	}
	return out
}

func pkgBuild(args []string) error {
	f := flag.NewFlagSet("pkg build", flag.ContinueOnError)
	out := f.String("o", "", "输出的文件，默认 名称-版本.tar.gz")
	var dir string
	if err := parse(f, args, &dir); err != nil {
		return err
	}
	if dir == "" {
		return errors.New("写上安装包的目录，例如 hiops pkg build ./elasticsearch")
	}
	s, err := pack.Load(dir)
	if err != nil {
		return err
	}
	file := *out
	if file == "" {
		file = fmt.Sprintf("%s-%s.tar.gz", s.Name, s.Version)
	}
	w, err := os.Create(file)
	if err != nil {
		return err
	}
	_, err = pack.Write(dir, w)
	if err = errors.Join(err, w.Close()); err != nil {
		os.Remove(file)
		return err
	}
	fmt.Println("✓ " + file)
	return nil
}

// demo 是示例安装包用的小网页服务，免得示例要另外下载东西。
func demo(args []string) error {
	f := flag.NewFlagSet("demo", flag.ContinueOnError)
	listen, dir := f.String("listen", "", "监听的地址"), f.String("dir", ".", "网页目录")
	get := f.String("get", "", "只取一个地址的内容")
	if err := parse(f, args); err != nil {
		return err
	}
	password := os.Getenv("DEMO_PASSWORD")
	if *get != "" {
		req, err := http.NewRequest(http.MethodGet, *get, nil)
		if err != nil {
			return err
		}
		req.SetBasicAuth("demo", password)
		res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("%s 返回 %s", *get, res.Status)
		}
		_, err = io.Copy(os.Stdout, res.Body)
		return err
	}
	root, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	files := http.FileServer(http.Dir(root))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			io.WriteString(w, "ok\n")
			return
		}
		if _, given, _ := r.BasicAuth(); password != "" && given != password {
			w.Header().Set("WWW-Authenticate", `Basic realm="demo"`)
			http.Error(w, "密码不对", http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".tpl") {
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	// 换新版本时旧进程可能还没退干净，等它放开端口。
	var l net.Listener
	for range 50 {
		if l, err = net.Listen("tcp", *listen); err == nil {
			return http.Serve(l, handler)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}
