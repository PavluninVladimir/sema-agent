#!/bin/sh
# UserPromptSubmit. Остальные хуки запускаются независимо от этого.
deny() {
    printf '%s\n' "$1" >&2
    exit 2
}
unavailable='Проверка памяти Сёмы не выполнена. Проверьте агента и доступ в Сёме на Mac.'
sema_bin=${SEMA_MEMORY_GATE_BIN:-"$HOME/go/bin/semaagent-memory-gate"}
[ -x "$sema_bin" ] || deny "$unavailable"
jq_bin=/usr/bin/jq
[ -x "$jq_bin" ] || jq_bin=$(command -v jq 2>/dev/null) || deny "$unavailable"
# Оставляем локальную диагностику без отправки команды провайдеру.
payload=$("$jq_bin" -ce '{cwd,model,diagnostic:(.prompt == "/sema-memory" or .prompt == "sema: память")}' 2>/dev/null) || deny "$unavailable"
result=$(printf '%s\n' "$payload" | "$sema_bin" -hook memory-gate -agent Codex 2>/dev/null) || deny "$unavailable"
[ "$(printf '%s\n' "$result" | "$jq_bin" -r '.version' 2>/dev/null)" = 1 ] || deny "$unavailable"
allowed=$(printf '%s\n' "$result" | "$jq_bin" -r '.allowed' 2>/dev/null)
if [ "$allowed" != true ]; then
    reason=$(printf '%s\n' "$result" | "$jq_bin" -r '.reason // empty' 2>/dev/null)
    deny "${reason:-$unavailable}"
fi
if [ "$(printf '%s\n' "$payload" | "$jq_bin" -r '.diagnostic')" = true ]; then
    deny 'Память Сёмы доступна. Можно отправить запрос.'
fi
printf '%s\n' "$result" |
    "$jq_bin" -ce 'select(.context | type == "string" and length > 0) | {hookSpecificOutput:{hookEventName:"UserPromptSubmit",additionalContext:.context}}' ||
    deny "$unavailable"
