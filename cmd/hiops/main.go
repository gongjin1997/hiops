package main

import (
	"log"
	"os"

	"hiops/cmd/hiops/cli"
	"hiops/internal/httpx"
)

func main() {
	// 启动前尽早启用实时日志脱敏；数据库加载与“系统管理 › 集成配置 › 安全”更新后自动热更新脱敏词（P4-15）。
	log.SetOutput(httpx.NewLiveSensitiveLogWriter(os.Stderr))
	if err := cli.Run(os.Args[1:], os.Stdout); err != nil {
		log.Fatal(err)
	}
}
