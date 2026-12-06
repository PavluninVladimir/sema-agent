#!/bin/sh
# Номер версии агента: «главная.младшая» из VERSION и номер выпуска —
# сколько раз основная ветка менялась после последней правки этого файла
# (по первому родителю: одно слияние — один выпуск). Слияние, которое меняет
# VERSION, даёт «.0»; следующее — «.1». Тот же порядок, что у Сёмы.
#
# Сборка не из чистой main получает «-dev»: такой номер ещё не занят
# выпуском и не должен с ним совпасть, а агент со сборкой руками сам не
# обновляется. Выпуск в CI ставит SEMA_AGENT_RELEASE=1.
set -eu
cd "$(dirname "$0")"
file=VERSION
base=$(tr -d ' \t\r\n' < "$file")
since=$(git log -1 --first-parent --format=%H -- "$file" 2>/dev/null || true)
if [ -z "$since" ]; then
	echo "$base.0-dev"
	exit 0
fi
v="$base.$(git rev-list --count --first-parent "$since..HEAD")"
if [ "${SEMA_AGENT_RELEASE:-}" != 1 ]; then
	if [ -n "$(git status --porcelain --untracked-files=no)" ] || [ "$(git branch --show-current)" != main ]; then
		v="$v-dev"
	fi
fi
echo "$v"
