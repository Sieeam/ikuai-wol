#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""SSH 到爱快路由器，抓取 ikuai-wol docker 应用的运行状态与日志（开发辅助）。

爱快需要先在「系统设置 → 远程维护」里开启 SSH，并设置独立的 SSH 密码
（它和 Web 后台密码不是同一套）。

凭证一律从环境变量读，不要写进代码：

    export IKUAI_SSH_HOST=192.168.1.1
    export IKUAI_SSH_USER=root
    export IKUAI_SSH_PASS=******
    python tools/ssh_diag.py

依赖：paramiko（pip install paramiko）
"""
import os
import sys

try:
    import paramiko
except ImportError:
    sys.exit("缺少依赖：pip install paramiko")

HOST = os.environ.get("IKUAI_SSH_HOST", "")
USER = os.environ.get("IKUAI_SSH_USER", "root")
PASS = os.environ.get("IKUAI_SSH_PASS", "")

APP = os.environ.get("IKUAI_APP_NAME", "ikuai-wol")

CMDS = [
    ("docker ps -a", "容器列表"),
    ("docker images | head -20", "镜像列表"),
    (f"cat /docker/apps/{APP}/status", "应用 status"),
    (f"cat /docker/apps/{APP}/log/run.status", "run.status"),
    (f"cat /docker/apps/{APP}/log/install.log", "install.log"),
    (f"cat /docker/apps/{APP}/log/run.log", "run.log"),
    (f"cat /docker/apps/{APP}/config/environment", "config/environment"),
    (f"ls -la /docker/apps/{APP}/ /docker/apps/{APP}/config /docker/apps/{APP}/data", "目录详情"),
    (f"find /docker/apps/{APP} -type f | head -50", "应用下所有文件"),
    ("docker network ls", "docker 网络"),
]


def main():
    if not HOST or not PASS:
        sys.exit("请先设置环境变量 IKUAI_SSH_HOST / IKUAI_SSH_USER / IKUAI_SSH_PASS")

    cli = paramiko.SSHClient()
    cli.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    try:
        cli.connect(HOST, username=USER, password=PASS, timeout=10,
                    allow_agent=False, look_for_keys=False)
    except Exception as e:
        print(f"❌ SSH 连接失败: {e}")
        sys.exit(1)

    print(f"✅ 已连接 {HOST}\n")
    for cmd, label in CMDS:
        print(f"========== {label} ==========")
        stdin, stdout, stderr = cli.exec_command(cmd, timeout=20)
        out = stdout.read().decode("utf-8", "replace")
        err = stderr.read().decode("utf-8", "replace")
        if out.strip():
            print(out.rstrip())
        if err.strip():
            print("[stderr]", err.rstrip())
        print()
    cli.close()


if __name__ == "__main__":
    main()
