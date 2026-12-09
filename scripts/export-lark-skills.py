#!/usr/bin/env python3
"""把 lark-cli 内建的飞书技能导出成 pi 可读取的目录结构。

@remarks lark-cli 把 25 个 lark-* 技能编译进二进制，通过 ``lark-cli skills
list/read`` 读取。pi 只认磁盘上的 ``<name>/SKILL.md``，所以构建镜像时导出一次。
技能内容与 CLI 版本同步，因此不要在仓库里存副本——换了 CLI 版本重新导出即可。

用法：python3 export-lark-skills.py <输出目录>
"""

import json
import os
import subprocess
import sys


def lark(*args):
    """调用 lark-cli 并解析 JSON 输出。"""
    raw = subprocess.check_output(["lark-cli"] + list(args))
    return json.loads(raw)


def walk(path, out_dir):
    """递归导出 path 下的所有文件。"""
    for entry in lark("skills", "list", path, "--json")["entries"]:
        if entry["is_dir"]:
            walk(entry["path"], out_dir)
            continue
        body = subprocess.check_output(["lark-cli", "skills", "read", entry["path"]])
        dest = os.path.join(out_dir, entry["path"])
        os.makedirs(os.path.dirname(dest), exist_ok=True)
        with open(dest, "wb") as fh:
            fh.write(body)


def main():
    if len(sys.argv) != 2:
        sys.exit("用法: export-lark-skills.py <输出目录>")
    out_dir = sys.argv[1]
    names = [s["name"] for s in lark("skills", "list", "--json")["skills"]]
    if not names:
        sys.exit("lark-cli 没有内建技能，无法导出")
    for name in names:
        walk(name, out_dir)
    print("exported %d skills to %s" % (len(names), out_dir))


if __name__ == "__main__":
    main()
