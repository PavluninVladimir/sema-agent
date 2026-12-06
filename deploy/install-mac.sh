#!/bin/sh
# Установка агента на маке из исходников — для разработки. Собирает
# бинарник и ставит его тем же deploy/install.sh, что и выпуск: служба
# описана в одном месте.
#
#   ./deploy/install-mac.sh [флаги install.sh]   # например --sema … --code …
#
# Метка службы — прежняя *.semaagent или SEMA_AGENT_LABEL. Удостоверения в
# ~/.sema-agent не трогаются: обновление на месте — замена бинарника.
#
# Имена переменных латиницей нарочно: /bin/sh на маке кириллических имён не
# принимает.
set -eu

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ARCH="$(go env GOARCH)"
OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

echo "== сборка"
make -C "$ROOT" mac
cp "$ROOT/dist/semaagent-darwin-$ARCH" "$OUT/"
(cd "$OUT" && shasum -a 256 "semaagent-darwin-$ARCH" >SHA256SUMS)

if [ -n "${SEMA_AGENT_LABEL:-}" ]; then
	set -- --label "$SEMA_AGENT_LABEL" "$@"
fi
SEMA_INSTALL_ARCH="$ARCH" sh "$ROOT/deploy/install.sh" --from "$OUT" "$@"
