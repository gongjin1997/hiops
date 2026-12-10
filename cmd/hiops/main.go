package main

import (
	"log"
	"os"

	"hiops/cmd/hiops/cli"
	"hiops/internal/httpx"
)

func main() {
	// 启动前尽早启用日志脱敏；待 P4-15 将日志脱敏词迁入数据库系统设置后移除此处的启动前环境变量回退。
	log.SetOutput(httpx.NewSensitiveLogWriter(os.Stderr, httpx.ParseSensitiveLogWords(os.Getenv("HIOPS_SECURITY_SENSITIVE_WORDS"))))
	if err := cli.Run(os.Args[1:], os.Stdout); err != nil {
		log.Fatal(err)
	}
}
