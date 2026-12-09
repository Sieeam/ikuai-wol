#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""ikuai-wol 原生应用市场包打包器 —— 生成爱快 V4「本地安装」用的 .ipkg

用法:
    python tools/build_native.py            # 打包 x86_64 + arm64
    python tools/build_native.py --verify   # 打包后校验包内结构

包格式（以 ikuai-bypass 官方发行包与 rtp2httpd 原生包 PR 为基准，实测可过本地安装）:
    tar.gz 内**顶层目录**为插件名:
    ikuai-wol/
    ├── manifest.json          name/version/display_name/image/description/type:"0"/requirements...
    ├── readme / changelog
    ├── app/
    │   ├── .env               CPUS_LIMIT/MEMORY_LIMIT/RESTART/APP_PORT_WEB/WOL_BCAST/WOL_PORT
    │   ├── environment        TZ 等运行时环境变量
    │   ├── option.json        应用市场渲染的配置表单（scope=config → 写回 .env）
    │   └── bin/ikuai-wol      静态 ELF（755）
    ├── scripts/               PRE_INST/POST_INST/PRE_UNINST/POST_UNINST/start/stop（全部 755）
    ├── log/run.log install.log（空文件，市场在 UI 里展示）
    └── ui/ico/app.png         应用图标
"""

import io
import json
import os
import re
import shutil
import struct
import sys
import tarfile
import time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SRC_DIR = os.path.join(ROOT, "src")
NATIVE_DIR = os.path.join(ROOT, "packaging", "native")
PKG_NAME = "ikuai-wol"
PKG_SRC = os.path.join(NATIVE_DIR, PKG_NAME)
STAGING_ROOT = os.path.join(NATIVE_DIR, ".staging")
DIST_DIR = os.path.join(ROOT, "dist")

# 输出文件名里的架构标识 → 二进制位置 + ELF machine
ARCHES = {
    "x86_64": {"bin": os.path.join(ROOT, "build", "linux-amd64", PKG_NAME), "elf_mach": 0x3E},
    "arm64": {"bin": os.path.join(ROOT, "build", "linux-arm64", PKG_NAME), "elf_mach": 0xB7},
}

# 可执行权限的相对路径
EXEC_FILES = [
    "app/bin/" + PKG_NAME,
    "scripts/PRE_INST.sh", "scripts/POST_INST.sh",
    "scripts/PRE_UNINST.sh", "scripts/POST_UNINST.sh",
    "scripts/start.sh", "scripts/stop.sh",
]


def read_version():
    """从 src/main.go 的 const version 读版本号，保证包与二进制一致"""
    with open(os.path.join(SRC_DIR, "main.go"), encoding="utf-8") as f:
        m = re.search(r'const\s+version\s*=\s*"([^"]+)"', f.read())
    if not m:
        raise SystemExit("在 src/main.go 里找不到 const version")
    return m.group(1)


def add_tree(tar, src_dir, arc_prefix):
    """递归加入目录；脚本与二进制 755，其余 644；跳过 .gitkeep"""
    for dirpath, dirnames, filenames in os.walk(src_dir):
        dirnames.sort()
        for fn in sorted(filenames):
            if fn == ".gitkeep":
                continue
            full = os.path.join(dirpath, fn)
            rel = os.path.relpath(full, src_dir).replace(os.sep, "/")
            arc = "%s/%s" % (arc_prefix, rel)
            info = tar.gettarinfo(full, arcname=arc)
            info.mode = 0o755 if rel in EXEC_FILES else 0o644
            info.uid = info.gid = 0
            info.uname = info.gname = "root"
            info.mtime = int(time.time())
            with open(full, "rb") as f:
                tar.addfile(info, f)


def build_one(arch, version, verify):
    meta = ARCHES[arch]
    if not os.path.isfile(meta["bin"]):
        raise SystemExit("缺少 %s 的二进制: %s（先交叉编译）" % (arch, meta["bin"]))

    staging_pkg = os.path.join(STAGING_ROOT, PKG_NAME)
    if os.path.isdir(STAGING_ROOT):
        shutil.rmtree(STAGING_ROOT)
    shutil.copytree(PKG_SRC, staging_pkg)

    # 注入二进制
    os.makedirs(os.path.join(staging_pkg, "app", "bin"), exist_ok=True)
    shutil.copyfile(meta["bin"], os.path.join(staging_pkg, "app", "bin", PKG_NAME))

    # 同步 manifest 的 version / image
    mpath = os.path.join(staging_pkg, "manifest.json")
    with open(mpath, encoding="utf-8") as f:
        manifest = json.load(f)
    manifest["version"] = version
    manifest["image"] = "%s-%s-%s" % (PKG_NAME, version, arch)
    with open(mpath, "w", encoding="utf-8") as f:
        json.dump(manifest, f, ensure_ascii=False, indent=2)
        f.write("\n")

    # 确保 log 占位文件存在
    os.makedirs(os.path.join(staging_pkg, "log"), exist_ok=True)
    for lf in ("run.log", "install.log"):
        p = os.path.join(staging_pkg, "log", lf)
        if not os.path.exists(p):
            open(p, "a").close()

    out = os.path.join(DIST_DIR, "%s-%s-%s.ipkg" % (PKG_NAME, version, arch))
    with tarfile.open(out, "w:gz") as tar:
        add_tree(tar, staging_pkg, PKG_NAME)

    print("✅ %s  (%s)" % (os.path.basename(out), human_size(out)))
    if verify:
        verify_pkg(out, arch, meta["elf_mach"], version)
    return out


def verify_pkg(path, arch, elf_mach, version):
    print("   包内结构校验:")
    expect = {
        PKG_NAME + "/manifest.json",
        PKG_NAME + "/readme",
        PKG_NAME + "/changelog",
        PKG_NAME + "/app/.env",
        PKG_NAME + "/app/environment",
        PKG_NAME + "/app/option.json",
        PKG_NAME + "/app/bin/" + PKG_NAME,
        PKG_NAME + "/log/run.log",
        PKG_NAME + "/log/install.log",
        PKG_NAME + "/ui/ico/app.png",
    } | {PKG_NAME + "/scripts/" + s for s in
         ("PRE_INST.sh", "POST_INST.sh", "PRE_UNINST.sh", "POST_UNINST.sh", "start.sh", "stop.sh")}

    seen = {}
    with tarfile.open(path) as tar:
        for m in tar.getmembers():
            seen[m.name] = m
            if m.isfile():
                print("     %-42s %s  %8d B" % (m.name, oct(m.mode), m.size))

    missing = expect - set(seen)
    assert not missing, "包内缺少: %s" % missing

    # 顶层目录检查：所有条目都必须挂在 ikuai-wol/ 下（本地安装按此解包）
    stray = [n for n in seen if not n.startswith(PKG_NAME + "/")]
    assert not stray, "存在顶层目录之外的条目: %s" % stray

    # 权限
    for rel in EXEC_FILES:
        name = PKG_NAME + "/" + rel
        assert seen[name].mode == 0o755, "%s 应为 755，实际 %s" % (name, oct(seen[name].mode))

    # manifest / option.json 合法性与字段
    with tarfile.open(path) as tar:
        manifest = json.loads(tar.extractfile(PKG_NAME + "/manifest.json").read().decode("utf-8"))
        option = json.loads(tar.extractfile(PKG_NAME + "/app/option.json").read().decode("utf-8"))
        elf_head = tar.extractfile(PKG_NAME + "/app/bin/" + PKG_NAME).read(20)

    assert manifest["name"] == PKG_NAME, "manifest.name 与顶层目录必须一致"
    assert manifest["type"] == "0", "原生包 type 应为 \"0\""
    assert manifest["version"] == version
    for field in ("display_name", "image", "description", "maintainer", "distributor", "requirements"):
        assert field in manifest, "manifest 缺字段 %s" % field
    for opt in option:
        for field in ("attrname", "label", "scope", "type"):
            assert field in opt, "option.json 项缺字段 %s: %s" % (field, opt)

    # 二进制必须是目标架构的静态 ELF
    assert elf_head[:4] == b"\x7fELF", "二进制不是 ELF"
    mach = struct.unpack("<H", elf_head[18:20])[0]
    assert mach == elf_mach, "二进制架构 0x%x 与包架构 %s 不符" % (mach, arch)
    assert not has_pt_interp(path), "二进制是动态链接，爱快 uclibc 环境跑不了"
    print("   ✅ 结构/权限/manifest/option/静态ELF(arch=0x%x) 全部通过" % elf_mach)


def has_pt_interp(path):
    with tarfile.open(path) as tar:
        data = tar.extractfile(PKG_NAME + "/app/bin/" + PKG_NAME).read(4096)
    if data[:4] != b"\x7fELF" or data[4] != 2:  # 只查 64 位
        return False
    e_phoff = struct.unpack("<Q", data[32:40])[0]
    e_phentsize = struct.unpack("<H", data[54:56])[0]
    e_phnum = struct.unpack("<H", data[56:58])[0]
    if e_phoff + e_phnum * e_phentsize > len(data):
        with tarfile.open(path) as tar:
            data = tar.extractfile(PKG_NAME + "/app/bin/" + PKG_NAME).read()
    for i in range(e_phnum):
        off = e_phoff + i * e_phentsize
        if struct.unpack("<I", data[off:off + 4])[0] == 3:
            return True
    return False


def human_size(path):
    n = os.path.getsize(path)
    for unit in ("B", "KB", "MB"):
        if n < 1024:
            return "%.1f %s" % (n, unit)
        n /= 1024.0
    return "%.1f GB" % n


def main():
    verify = "--verify" in sys.argv
    version = read_version()
    os.makedirs(DIST_DIR, exist_ok=True)
    print("打包 %s v%s（原生应用市场包，type 0），架构: %s" % (PKG_NAME, version, ", ".join(ARCHES)))
    built = [build_one(a, version, verify) for a in ARCHES]
    if os.path.isdir(STAGING_ROOT):
        shutil.rmtree(STAGING_ROOT)
    print("\n产物目录: %s" % DIST_DIR)
    for b in built:
        print("  %s" % b)


if __name__ == "__main__":
    main()
