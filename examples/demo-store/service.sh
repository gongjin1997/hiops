#!/bin/sh
# 启动和停止。安装要能重复执行：先停旧的，再起新的。
set -eu
dir=$HOME/.hiops-demo/$HIOPS_INSTALL # 不放在工作目录里：升级会换一个新的工作目录
pid=$dir/pid
log=$dir/log

stop() {
  [ -f "$pid" ] || return 0
  kill "$(cat "$pid")" 2>/dev/null || true
  rm -f "$pid"
}

case $1 in
  start)
    stop
    mkdir -p "$dir"
    # 真的服务应该写成 systemd 单元，这里只求在哪台机器上都能跑
    DEMO_PASSWORD=$PASSWORD setsid nohup "$HIOPS_BIN" demo --listen ":$PORT" --dir data >"$log" 2>&1 </dev/null &
    echo $! >"$pid"
    sleep 1
    kill -0 "$(cat "$pid")" 2>/dev/null || { cat "$log"; exit 1; } # 没起来就当场报错，不等到检查那一步
    echo "已启动，进程 $(cat "$pid")，日志 $log"
    ;;
  stop)
    stop
    rm -rf "$dir"
    echo "已停止"
    ;;
esac
