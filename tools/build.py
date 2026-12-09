#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""ikuai-wol 插件打包器 —— 生成爱快应用市场「本地安装」用的 .ipkg / .ipk

用法:
    python tools/build.py            # 打包 x86_64 + arm64（同时产出 .ipkg 与 .ipk）
    python tools/build.py --verify   # 打包后校验包内结构

后缀说明：爱快「本地安装」的文件选择器按后缀过滤，官方生态包用 .ipkg；
两种后缀**内容逐字节相同**（同一份 tar.gz），按界面提示上传对应后缀即可。

打包格式遵循 iKuaiPatch/plugins 的约定（.ipkg / .ipk 实为 tar.gz）：
    ./html/index.html          管理页面（会被软链到 /usr/ikuai/www/plugins/<name>）
    ./html/logo.png            图标
    ./html/metadata.json       框架读取的插件元数据（不含 bin/arch 等打包字段）
    ./script/service.sh        服务脚本（软链到 /usr/ikuai/function/plugin_<name>）
    ./install.sh               安装/卸载钩子（权限 755）
    ./bin/ikuai-wol            按架构注入的静态二进制（权限 755）
    ./config.example.json      默认配置模板
"""

import io
import json
import os
import shutil
import sys
import tarfile
import time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
PLUGIN_DIR = os.path.join(ROOT, "packaging", "ikuai-patch-legacy", "ikuai-wol")
BUILD_DIR = os.path.join(ROOT, "build")
DIST_DIR = os.path.join(ROOT, "dist")

# 各架构对应的构建产物
ARCH_BIN = {
    "x86_64": os.path.join(BUILD_DIR, "linux-amd64", "ikuai-wol"),
    "arm64": os.path.join(BUILD_DIR, "linux-arm64", "ikuai-wol"),
}


def default_mode(path_or_data):
    """可执行文件（脚本/ELF）给 755，其余 644"""
    if isinstance(path_or_data, str):
        if path_or_data.endswith((".sh", ".lua")):
            return 0o755
        with open(path_or_data, "rb") as f:
            head = f.read(4)
    else:
        head = path_or_data[:4]
        path_or_data = None
    if head[:2] == b"#!" or head[:4] == b"\x7fELF":
        return 0o755
    return 0o644


def add_raw(tar, arcname, data, mode=None):
    if isinstance(data, str):
        data = data.encode("utf-8")
    info = tarfile.TarInfo(name=arcname)
    info.size = len(data)
    info.mode = mode if mode is not None else default_mode(data)
    info.mtime = time.time()
    tar.addfile(info, io.BytesIO(data))


def add_file(tar, src, arcname, mode=None):
    info = tar.gettarinfo(src, arcname=arcname)
    info.mode = mode if mode is not None else default_mode(src)
    info.mtime = time.time()
    with open(src, "rb") as f:
        tar.addfile(info, f)


def add_dir(tar, src_dir, dest_prefix):
    if not os.path.isdir(src_dir):
        return
    for name in sorted(os.listdir(src_dir)):
        full = os.path.join(src_dir, name)
        arc = "%s/%s" % (dest_prefix, name)
        if os.path.isdir(full):
            add_dir(tar, full, arc)
        else:
            add_file(tar, full, arc)


def build_one(meta, arch, ts, verify):
    if arch not in ARCH_BIN:
        raise SystemExit("不支持的架构: %s" % arch)
    bin_path = ARCH_BIN[arch]
    if not os.path.isfile(bin_path):
        raise SystemExit("缺少 %s 的二进制: %s\n请先执行交叉编译（见 build.sh）" % (arch, bin_path))

    full_name = "plugin-%s-%s-v%s-Build%s" % (meta["name"], arch, meta["version"], ts)
    ipkg_path = os.path.join(DIST_DIR, full_name + ".ipkg")
    ipk_path = os.path.join(DIST_DIR, full_name + ".ipk")

    # 框架读取的元数据：只保留展示字段
    frame_meta = {
        "name": meta["name"],
        "alias": meta["alias"],
        "manufacturer": meta["manufacturer"],
        "version": meta["version"],
        "type": meta["type"],
        "description": meta["description"],
        "releasenotes": meta.get("releasenotes", ""),
        "upgradetype": meta.get("upgradetype", ""),
    }

    with tarfile.open(ipkg_path, "w:gz") as tar:
        # 管理页面
        add_dir(tar, os.path.join(PLUGIN_DIR, "html"), "./html")
        add_file(tar, os.path.join(PLUGIN_DIR, "logo.png"), "./html/logo.png")
        add_raw(tar, "./html/metadata.json", json.dumps(frame_meta, ensure_ascii=False, indent=4))

        # 服务脚本
        add_dir(tar, os.path.join(PLUGIN_DIR, "script"), "./script")

        # 安装钩子
        add_file(tar, os.path.join(PLUGIN_DIR, "install.sh"), "./install.sh", mode=0o755)

        # 额外文件（include 列表）
        for item in meta.get("include", []):
            src = os.path.join(PLUGIN_DIR, item)
            if os.path.isdir(src):
                add_dir(tar, src, "./" + item)
            elif os.path.isfile(src):
                add_file(tar, src, "./" + item)
            else:
                print("  ⚠️ include 中的 %s 不存在，已跳过" % item, file=sys.stderr)

        # 架构二进制 → bin/ikuai-wol
        add_file(tar, bin_path, "./bin/ikuai-wol", mode=0o755)

    # 同步一份 .ipk —— 同一份字节，兼容只认 .ipk 的旧版安装界面
    shutil.copyfile(ipkg_path, ipk_path)

    print("✅ %s  (%s)" % (os.path.basename(ipkg_path), human_size(ipkg_path)))
    if verify:
        verify_ipk(ipkg_path)
        # 双后缀必须逐字节一致，否则说明复制出了问题
        with open(ipkg_path, "rb") as a, open(ipk_path, "rb") as b:
            assert a.read() == b.read(), ".ipkg 与 .ipk 内容不一致"
        print("   ✅ .ipkg 与 .ipk 内容一致（sha256 %s）" % sha256_short(ipkg_path))
    return ipkg_path


def human_size(path):
    n = os.path.getsize(path)
    for unit in ("B", "KB", "MB"):
        if n < 1024:
            return "%.1f %s" % (n, unit)
        n /= 1024.0
    return "%.1f GB" % n


def sha256_short(path):
    import hashlib
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()[:16]


def verify_ipk(path):
    """校验包内结构与权限，任何异常直接报错"""
    print("   包内结构校验:")
    expect = {
        "./html/index.html",
        "./html/logo.png",
        "./html/metadata.json",
        "./script/service.sh",
        "./install.sh",
        "./bin/ikuai-wol",
        "./config.example.json",
    }
    seen = {}
    with tarfile.open(path) as tar:
        for m in tar.getmembers():
            name = "./" + m.name.lstrip("./")
            mode = oct(m.mode)
            seen[name] = mode
            if m.isfile():
                print("     %-28s %s  %6d B" % (name, mode, m.size))

    missing = expect - set(seen)
    assert not missing, "包内缺少必需文件: %s" % missing
    for f in ("./install.sh", "./script/service.sh", "./bin/ikuai-wol"):
        assert seen[f] == "0o755", "%s 权限应为 755，实际 %s" % (f, seen[f])
    assert seen["./html/metadata.json"] == "0o644", "metadata.json 权限应为 644"

    # 二进制必须是目标架构的静态 ELF
    with tarfile.open(path) as tar:
        data = tar.extractfile("./bin/ikuai-wol").read(20)
    assert data[:4] == b"\x7fELF", "bin/ikuai-wol 不是 ELF"
    print("   ✅ 结构/权限/ELF 校验通过")


def main():
    verify = "--verify" in sys.argv

    with open(os.path.join(PLUGIN_DIR, "metadata.json"), encoding="utf-8") as f:
        meta = json.load(f)

    for required in ("logo.png", "install.sh", "html/index.html", "script/service.sh"):
        p = os.path.join(PLUGIN_DIR, required)
        if not os.path.isfile(p):
            raise SystemExit("缺少源文件: %s" % p)

    os.makedirs(DIST_DIR, exist_ok=True)
    ts = time.strftime("%Y%m%d%H%M", time.localtime())

    archs = meta.get("arch") or ["x86_64"]
    print("打包 %s v%s，架构: %s" % (meta["name"], meta["version"], ", ".join(archs)))
    built = [build_one(meta, a, ts, verify) for a in archs]

    print("\n产物目录: %s" % DIST_DIR)
    for b in built:
        print("  %s" % b)


if __name__ == "__main__":
    main()
