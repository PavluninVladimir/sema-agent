#!/bin/sh
# Сборка SemaInstaller.pkg (только на маке: pkgbuild).
#
#   deploy/pkg/build.sh <папка агента> <версия> [<папка меню агента>] [<выход.pkg>]
#
# Папка агента — выпуск: semaagent-darwin-amd64, semaagent-darwin-arm64 и
# SHA256SUMS. Папка меню агента (необязательно) — sema-desk.zip, SHA256SUMS
# выпуска приложения и его номер в sema-desk.version; нет приложения —
# пакет без него, агент установит меню сам.
#
# Суммы сверяются здесь и ещё раз — install.sh на машине человека: в
# пакет кладётся один SHA256SUMS на всё, что в нём лежит.
#
# Рядом с пакетом ложится SemaInstaller.txt — что внутри. По нему CI раз в
# сутки решает, не пора ли пересобрать пакет с новой версией меню агента.
set -eu

[ $# -ge 2 ] || {
	echo "использование: $0 <папка агента> <версия> [<папка меню агента>] [<выход.pkg>]" >&2
	exit 2
}
dist=$1
version=$2
desk=${3:-}
out=${4:-SemaInstaller.pkg}
here=$(cd "$(dirname "$0")" && pwd)

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
root="$tmp/root"
mkdir -p "$root" "$tmp/scripts"

# sums <SHA256SUMS> <файл>... — строки этих файлов, сверенные
sums() {
	list=$1
	shift
	for f in "$@"; do
		line=$(awk -v f="$f" '$2 == f || $2 == "*" f { print; exit }' "$list")
		[ -n "$line" ] || {
			echo "$f нет в $list" >&2
			exit 1
		}
		printf '%s\n' "$line"
	done
}

sums "$dist/SHA256SUMS" semaagent-darwin-amd64 semaagent-darwin-arm64 >"$root/SHA256SUMS"
(cd "$dist" && shasum -a 256 -c "$root/SHA256SUMS")
cp "$dist/semaagent-darwin-amd64" "$dist/semaagent-darwin-arm64" "$root/"
cp "$here/../install.sh" "$root/install.sh"

desk_v=""
if [ -n "$desk" ] && [ -f "$desk/sema-desk.zip" ]; then
	sums "$desk/SHA256SUMS" sema-desk.zip >"$tmp/desk.sums"
	(cd "$desk" && shasum -a 256 -c "$tmp/desk.sums")
	cat "$tmp/desk.sums" >>"$root/SHA256SUMS"
	cp "$desk/sema-desk.zip" "$root/"
	desk_v=$(tr -d '[:space:]' <"$desk/sema-desk.version")
	printf '%s\n' "$desk_v" >"$root/sema-desk.version"
fi

cp "$here/postinstall" "$tmp/scripts/postinstall"
chmod 755 "$tmp/scripts/postinstall"
# без расширенных атрибутов: иначе в пакет едут спутники ._* (метки
# карантина и происхождения скачанных файлов)
xattr -cr "$root" "$tmp/scripts" 2>/dev/null || true
COPYFILE_DISABLE=1 pkgbuild --root "$root" --scripts "$tmp/scripts" \
	--identifier io.github.pavluninvladimir.semaagent.installer \
	--version "$version" --install-location "/Library/Application Support/SemaAgent" \
	"$out"

desk_tag=""
if [ -n "$desk" ] && [ -f "$desk/sema-desk.version" ]; then
	desk_tag=$(tr -d '[:space:]' <"$desk/sema-desk.version")
fi
{
	printf 'агент %s\n' "$version"
	printf 'Меню агента %s\n' "${desk_tag:-нет}"
	if [ -n "$desk_v" ]; then
		echo "приложение в пакете: да"
	else
		echo "приложение в пакете: нет — агент поставит его сам"
	fi
} >"$(dirname "$out")/SemaInstaller.txt"
echo "собрано: $out (Сёма Агент $version, меню агента ${desk_v:-не в пакете})"
