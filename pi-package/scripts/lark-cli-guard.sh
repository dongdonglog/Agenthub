#!/bin/sh
# lark-cli 写权限护栏：只放行「文档 / 任务」域内的写操作。
#
# 为什么需要它：lark-cli 本身没有只读模式（config 只能设 dpop），而 pi 拿到
# 的是应用级 bot 凭据，能发消息、改多维表格、建群。AgentHub 的约定是写操作
# 走审批通路，不能让模型用 CLI 绕过。所以这里按域拦截，读操作一律放行。
#
# 用法：本脚本替换 /usr/local/bin/lark-cli，真实二进制移到 lark-cli-real。
# 判断只依赖参数里的域与动词，不执行任何网络请求。

set -eu

REAL="/usr/local/bin/lark-cli-real"

# 允许写入的域：文档类与任务。其余域只读。
ALLOW_WRITE="doc docs wiki markdown task base bitable"

# 写动词：命中即视为写操作。读动词（list/get/search/fetch/read/download 等）不在此列。
WRITE_VERBS='(^|[[:space:]+_.-])(create|update|delete|patch|put|post|upload|add|remove|set|move|copy|rename|import|export|transfer|send|reply|forward|recall|subscribe|unsubscribe|pin|unpin|mute|unmute|start|stop|finish|complete|approve|reject|cancel|apply|enable|disable|grant|revoke|batch[-_]create|batch[-_]update|batch[-_]delete|batch[-_]write|add[-_]row|add[-_]rows|append|insert|write[-_]|[-_]write|clear|reset|upload[-_]|[-_]upload|create[-_]|[-_]create|update[-_]|[-_]update|delete[-_]|[-_]delete)([[:space:]]|$)'

domain=""
for arg in "$@"; do
  case "$arg" in
    -*) continue ;;          # 跳过 flag
    *)  domain="$arg"; break ;;
  esac
done

if [ -z "$domain" ]; then
  exec "$REAL" "$@"
fi

allowed=""
for d in $ALLOW_WRITE; do
  if [ "$domain" = "$d" ]; then allowed=1; break; fi
done

if [ -n "$allowed" ]; then
  exec "$REAL" "$@"
fi

# 非允许域：命中写动词即拒绝，读操作照常放行。
joined=" $* "
if printf '%s' "$joined" | grep -Eq "$WRITE_VERBS"; then
  cat >&2 <<EOF
[agentHub] 已阻断对「$domain」域的写操作。

当前策略：只允许在文档（doc/docs/wiki/markdown）、任务（task）与多维表格（base）域写入。
发消息、改多维表格、建群、改日历等写操作请走审批通路（request_approval），
或者让人工在飞书里完成。读操作不受限制。

如果你认为这是误判，请把命令与用途写进结论，交给人工确认。
EOF
  exit 3
fi

exec "$REAL" "$@"
