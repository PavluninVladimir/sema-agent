#!/bin/sh
# Разовый запуск Codex. Проверка обязательна и для отдельного запуска.
set -eu
dir=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
task=${1:-}
[ -n "$task" ] || { printf '%s\n' 'Нужно задание: exec.sh «что сделать» [папка].' >&2; exit 2; }
workspace=$(CDPATH= cd -- "${2:-.}" && pwd)
# Без явного запуска указанной модели используем политику для облака.
model=${SEMA_CODEX_MODEL:-облако}
proof=$(jq -n --arg cwd "$workspace" --arg model "$model" '{cwd:$cwd,model:$model}' | "$dir/memory-gate.sh")
context=$(printf '%s\n' "$proof" | jq -er '.hookSpecificOutput.additionalContext')
prompt="$task

Память Сёмы по этой папке
$context"

cd "$workspace"
if [ -n "${SEMA_CODEX_MODEL:-}" ]; then
    exec codex exec --approve-for-me --skip-git-repo-check -m "$SEMA_CODEX_MODEL" "$prompt" </dev/null
fi
exec codex exec --approve-for-me --skip-git-repo-check "$prompt" </dev/null
