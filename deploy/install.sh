#!/bin/sh
# Установщик агента Сёмы — мак и Linux, служба от имени человека.
#
#   curl -fsSL https://github.com/PavluninVladimir/sema-agent/releases/latest/download/install.sh | sh
#   curl -fsSL …/install.sh | sh -s -- --sema https://sema.example.org --code <код>
#
# Берёт последний выпуск под эту систему и процессор, сверяет сумму с
# SHA256SUMS того же выпуска и проверяет, что бинарник запускается, — и
# только потом кладёт его в ~/.local/bin (прежний остаётся рядом, .prev).
# Служба человека — launchd на маке, systemd --user на Linux — запускает
# агента демоном (-daemon), дальше он обновляется сам (-update-via).
# На маке агент сам устанавливает меню агента; пока ни одна Сёма не
# подключена, окно подключения открывается само.
#
# Флаги:
#   --sema <адрес> --code <код>  сразу подключить Сёму; код — в Сёме,
#                                «Настройки → Агенты → Пригласить»
#   --link <хост:порт>           адрес провода, если это не хост Сёмы и 8766
#   --from <папка>               бинарники и SHA256SUMS уже на диске (пакет,
#                                сборка из исходников) — без сети
#   --label <метка>              метка службы launchd; по умолчанию — метка
#                                прежней службы *.semaagent или DEFAULT_LABEL
#   --no-start                   разложить файлы, службу не трогать
#   --remove                     снять службу и бинарник; удостоверения в
#                                ~/.sema-agent остаются
#
# Повторный запуск — обновление на месте: удостоверения не трогаются,
# метка и адрес провода (-link) прежней службы сохраняются, вторая служба
# не появляется.
#
# Имена переменных латиницей нарочно: /bin/sh на маке кириллических имён не
# принимает, а `sh -n` этого не показывает. Сценарий обязан работать и в
# dash (Debian, Ubuntu): никаких [[ ]], local, массивов и echo -e.
set -eu

REPO="${SEMA_AGENT_REPO:-PavluninVladimir/sema-agent}"
DEFAULT_LABEL="io.github.pavluninvladimir.semaagent"

say() { printf '%s\n' "$*"; }
die() {
	printf 'установка агента: %s\n' "$*" >&2
	exit 1
}

usage() {
	say "установка агента Сёмы:"
	say "  install.sh [--sema <адрес> --code <код>] [--link <хост:порт>] [--from <папка>]"
	say "             [--label <метка>] [--no-start] [--remove]"
}

SEMA_URL=""
CODE=""
LINK=""
FROM=""
LABEL=""
START=1
REMOVE=0
while [ $# -gt 0 ]; do
	case "$1" in
	--sema | --code | --link | --from | --label)
		[ $# -ge 2 ] || die "у $1 нет значения"
		case "$1" in
		--sema) SEMA_URL=$2 ;;
		--code) CODE=$2 ;;
		--link) LINK=$2 ;;
		--from) FROM=$2 ;;
		--label) LABEL=$2 ;;
		esac
		shift 2
		;;
	--no-start)
		START=0
		shift
		;;
	--remove)
		REMOVE=1
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		usage >&2
		die "непонятный флаг $1"
		;;
	esac
done
if [ -n "$CODE" ] && [ -z "$SEMA_URL" ]; then
	die "--code без --sema: назовите адрес Сёмы, выдавшей код"
fi

[ -n "${HOME:-}" ] || die "не задан HOME"
if [ "$(id -u)" = 0 ] && [ "${SEMA_INSTALL_AS_ROOT:-}" != 1 ]; then
	die "ставится от имени человека, не root: служба и ~/.sema-agent — его. Общая машина со службой системы — deploy/README.md"
fi

# система и процессор; SEMA_INSTALL_OS/ARCH — только для тестов
os=${SEMA_INSTALL_OS:-}
if [ -z "$os" ]; then
	case "$(uname -s)" in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*) die "система $(uname -s) не поддерживается: только macOS и Linux" ;;
	esac
fi
arch=${SEMA_INSTALL_ARCH:-}
if [ -z "$arch" ]; then
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*) die "процессор $(uname -m) не поддерживается: только x86-64 и arm64" ;;
	esac
	# под Rosetta uname называет x86_64 и на Apple Silicon
	if [ "$os" = darwin ] && [ "$arch" = amd64 ] &&
		[ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = 1 ]; then
		arch=arm64
	fi
fi

BIN_DIR="$HOME/.local/bin"
BIN="$BIN_DIR/semaagent"
STATE="$HOME/.sema-agent"
AGENTS_DIR="$HOME/Library/LaunchAgents"
UNIT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
UNIT="$UNIT_DIR/semaagent.service"
uid=$(id -u)
rc=0

# --- служба: что стоит сейчас -------------------------------------------

# plists — файлы служб агента в LaunchAgents, по одному в строке.
plists() {
	for p in "$AGENTS_DIR"/*.semaagent.plist; do
		if [ -f "$p" ]; then
			printf '%s\n' "$p"
		fi
	done
}

# plist_link — значение после -link в ProgramArguments (пусто — нет).
plist_link() {
	awk '
		/<key>ProgramArguments<\/key>/ { args = 1 }
		args {
			s = $0
			while (match(s, /<string>[^<]*<\/string>/)) {
				v = substr(s, RSTART + 8, RLENGTH - 17)
				if (want) { print v; exit }
				if (v == "-link") want = 1
				s = substr(s, RSTART + RLENGTH)
			}
			if ($0 ~ /<\/array>/) exit
		}' "$1"
}

# unit_link — то же из ExecStart юнита.
unit_link() {
	sed -n 's/^ExecStart=.*[[:space:]]-link[[:space:]][[:space:]]*\([^[:space:]]*\).*/\1/p' "$1" | head -n 1
}

# loaded — службы агента, известные launchd сейчас.
loaded() {
	launchctl list 2>/dev/null | awk '{ print $3 }' | grep '\.semaagent$' || true
}

# bootout_wait — снять службу и дождаться, пока launchd её отпустит:
# bootout возвращается раньше, и следующий bootstrap падает с
# «Input/output error» (наступали 27 сентября 2026).
bootout_wait() {
	launchctl bootout "gui/$uid/$1" 2>/dev/null || true
	i=0
	while launchctl print "gui/$uid/$1" >/dev/null 2>&1; do
		i=$((i + 1))
		if [ "$i" -gt 50 ]; then
			die "служба $1 не уходит после bootout — снимите её руками: launchctl bootout gui/$uid/$1"
		fi
		sleep 0.2
	done
}

# --- снять ---------------------------------------------------------------

if [ "$REMOVE" = 1 ]; then
	if [ "$os" = darwin ]; then
		for p in $(plists); do
			l=$(basename "$p" .plist)
			if [ "$START" = 1 ]; then
				bootout_wait "$l"
			fi
			rm -f "$p"
			say "служба $l снята"
		done
		if [ "$START" = 1 ]; then
			for l in $(loaded); do
				bootout_wait "$l"
				say "служба $l снята"
			done
		fi
	else
		if [ "$START" = 1 ] && command -v systemctl >/dev/null 2>&1; then
			systemctl --user disable --now semaagent >/dev/null 2>&1 || true
		fi
		if [ -f "$UNIT" ]; then
			rm -f "$UNIT"
			say "служба semaagent снята"
		fi
		if [ "$START" = 1 ] && command -v systemctl >/dev/null 2>&1; then
			systemctl --user daemon-reload >/dev/null 2>&1 || true
		fi
	fi
	rm -f "$BIN" "$BIN.prev"
	say "агент снят. Удостоверения, журнал и приложение остались в $STATE:"
	say "  забыть совсем — удалите эту папку и отзовите агента в Сёме («Настройки → Агенты»)."
	exit 0
fi

# --- скачать и проверить -------------------------------------------------

asset="semaagent-$os-$arch"
tmp=$(mktemp -d 2>/dev/null || mktemp -d -t semaagent)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT TERM

fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto '=https' --tlsv1.2 --retry 3 -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		die "нужен curl или wget"
	fi
}

sha256_of() {
	if command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{ print $1 }'
	elif command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{ print $1 }'
	else
		die "нечем сверить сумму: нужен shasum или sha256sum"
	fi
}

# check_sum — файл обязан стоять в SHA256SUMS и совпасть с ним.
check_sum() {
	want=$(awk -v f="$2" '$2 == f || $2 == "*" f { print $1; exit }' "$1")
	[ -n "$want" ] || die "$2 нет в SHA256SUMS — выпуск неполон, ничего не ставлю"
	got=$(sha256_of "$3")
	[ "$got" = "$want" ] || die "сумма $2 не сошлась с SHA256SUMS (ждали $want, пришло $got) — ничего не ставлю"
}

if [ -n "$FROM" ]; then
	[ -f "$FROM/$asset" ] || die "в $FROM нет $asset"
	[ -f "$FROM/SHA256SUMS" ] || die "в $FROM нет SHA256SUMS"
	cp "$FROM/$asset" "$tmp/$asset"
	cp "$FROM/SHA256SUMS" "$tmp/SHA256SUMS"
	say "== агент из $FROM"
else
	base="https://github.com/$REPO/releases/latest/download"
	say "== скачиваю $asset ($REPO, последний выпуск)"
	fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS" || die "не скачался SHA256SUMS с $base"
	fetch "$base/$asset" "$tmp/$asset" || die "не скачался $asset с $base"
fi
check_sum "$tmp/SHA256SUMS" "$asset" "$tmp/$asset"
chmod 755 "$tmp/$asset"
version=$("$tmp/$asset" -version 2>/dev/null) ||
	die "$asset не запускается на этой машине ($(uname -s) $(uname -m)) — ничего не ставлю"
say "сумма сошлась, агент $version"

# --- положить -------------------------------------------------------------

mkdir -p "$BIN_DIR" "$STATE"
# в каталоге состояния удостоверения — только владельцу
chmod 700 "$STATE"
# рядом и переименованием: живой процесс держит свой файл, и запись
# поверх дала бы «text file busy»
cp "$tmp/$asset" "$BIN.new"
chmod 755 "$BIN.new"
if [ -f "$BIN" ]; then
	cp -p "$BIN" "$BIN.prev"
fi
mv -f "$BIN.new" "$BIN"
say "== $BIN"

# newer — версия $1 новее $2 (номера «главная.младшая.выпуск»)
newer() {
	awk -v a="$1" -v b="$2" 'BEGIN {
		n = split(a, x, "."); m = split(b, y, ".")
		k = n > m ? n : m
		for (i = 1; i <= k; i++) {
			if ((x[i] + 0) > (y[i] + 0)) exit 0
			if ((x[i] + 0) < (y[i] + 0)) exit 1
		}
		exit 1
	}'
}

# Меню агента из пакета: раскладывается сразу, чтобы окно подключения не
# ждало скачивания. Без пакета приложение ставит сам агент.
if [ "$os" = darwin ] && [ -n "$FROM" ] && [ -f "$FROM/sema-desk.zip" ] && [ -f "$FROM/sema-desk.version" ]; then
	check_sum "$tmp/SHA256SUMS" sema-desk.zip "$FROM/sema-desk.zip"
	desk_v=$(tr -d '[:space:]' <"$FROM/sema-desk.version")
	tools="$STATE/tools"
	have=""
	if [ -f "$tools/sema-desk.version" ]; then
		have=$(tr -d '[:space:]' <"$tools/sema-desk.version")
	fi
	if [ -z "$have" ] || [ ! -d "$tools/SemaDesk.app" ] || newer "$desk_v" "$have"; then
		mkdir -p "$tools/.sema-desk-pkg"
		stage=$(mktemp -d "$tools/.sema-desk-pkg/XXXXXX")
		ditto -x -k "$FROM/sema-desk.zip" "$stage"
		[ -x "$stage/SemaDesk.app/Contents/MacOS/SemaDesk" ] || die "в sema-desk.zip нет SemaDesk.app"
		if [ -d "$tools/SemaDesk.app" ]; then
			mv "$tools/SemaDesk.app" "$stage/old.app"
		fi
		mv "$stage/SemaDesk.app" "$tools/SemaDesk.app"
		printf '%s\n' "$desk_v" >"$tools/sema-desk.version"
		rm -rf "$stage"
		lsr=/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister
		if [ -x "$lsr" ]; then
			"$lsr" -f "$tools/SemaDesk.app" >/dev/null 2>&1 || true
		fi
		say "== Меню агента $desk_v"
	else
		say "Меню агента $have уже установлено"
	fi
fi

# --- подключить Сёму ------------------------------------------------------

has_sema() {
	if [ -f "$STATE/cert.pem" ]; then
		return 0
	fi
	for c in "$STATE"/semas/*/cert.pem; do
		if [ -f "$c" ]; then
			return 0
		fi
	done
	return 1
}

if [ -n "$CODE" ]; then
	say "== подключаю Сёму $SEMA_URL"
	# -add: первая подключённая становится главной, а при уже
	# подключённой главной эта встаёт рядом — удостоверения не затираются
	set -- -enroll "$CODE" -sema "$SEMA_URL" -add -home "$STATE"
	if [ -n "$LINK" ]; then
		set -- "$@" -link "$LINK"
	fi
	if ! "$BIN" "$@"; then
		say "Сёма не подключена (причина выше). Агент поставлен: подключите её из меню агента или повторите с новым кодом."
		rc=1
	fi
fi

# --- служба ---------------------------------------------------------------

if [ "$os" = darwin ]; then
	old_link=""
	if [ -z "$LABEL" ]; then
		for p in $(plists); do
			LABEL=$(basename "$p" .plist)
			break
		done
	fi
	LABEL=${LABEL:-$DEFAULT_LABEL}
	plist="$AGENTS_DIR/$LABEL.plist"
	if [ -f "$plist" ]; then
		old_link=$(plist_link "$plist")
	fi
	mkdir -p "$AGENTS_DIR"
	{
		cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!--
  Агент Сёмы. Файл пишет deploy/install.sh: повторный запуск установщика
  перепишет его, сохранив метку и -link.
  PATH задан нарочно: агент ищет языковые серверы, ctags и ripgrep, а
  launchd даёт службе пустой PATH; без ~/go/bin не находится gopls, и Go
  отвечает ярусом ctags вместо lsp — молча, просто хуже.
-->
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key><array>
    <string>$BIN</string>
    <string>-daemon</string>
EOF
		if [ -n "$old_link" ]; then
			printf '    <string>-link</string><string>%s</string>\n' "$old_link"
		fi
		cat <<EOF
    <string>-update-via</string><string>launchd:$LABEL</string>
    <string>-home</string><string>$STATE</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>$HOME/go/bin:$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$STATE/agent.log</string>
  <key>StandardErrorPath</key><string>$STATE/agent.log</string>
</dict></plist>
EOF
	} >"$plist.new"
	if command -v plutil >/dev/null 2>&1; then
		plutil -lint "$plist.new" >/dev/null || die "plist службы не прошёл plutil -lint: $plist.new"
	fi
	mv -f "$plist.new" "$plist"
	say "== служба launchd $LABEL${old_link:+ (провод $old_link)}"
	if [ "$START" = 1 ]; then
		# прежняя служба агента под другой меткой — снять, иначе их две на
		# одну дверь и одно удостоверение
		for l in $( (loaded; for p in $(plists); do basename "$p" .plist; done) | sort -u); do
			if [ "$l" != "$LABEL" ]; then
				bootout_wait "$l"
				rm -f "$AGENTS_DIR/$l.plist"
				say "прежняя служба $l снята"
			fi
		done
		# bootout перед bootstrap, а не kickstart: kickstart не видит
		# изменений в plist
		bootout_wait "$LABEL"
		launchctl bootstrap "gui/$uid" "$plist" || die "launchd не принял службу $plist"
	fi
else
	old_link=""
	if [ -f "$UNIT" ]; then
		old_link=$(unit_link "$UNIT")
		case "$old_link" in
		*@*) old_link="" ;; # незаполненная заглушка шаблона
		esac
	fi
	mkdir -p "$UNIT_DIR"
	{
		cat <<'EOF'
# Агент Сёмы — служба человека (systemctl --user). Файл пишет
# deploy/install.sh: повторный запуск установщика перепишет его,
# сохранив -link.
[Unit]
Description=Агент Сёмы
After=network-online.target

[Service]
Type=simple
EOF
		printf 'ExecStart=%%h/.local/bin/semaagent -daemon%s -update-via systemd-user:semaagent -home %%h/.sema-agent\n' \
			"${old_link:+ -link $old_link}"
		cat <<'EOF'
# PATH задан нарочно: агент ищет языковые серверы, ctags и ripgrep, а
# служба получает урезанный PATH; без ~/go/bin не находится gopls
Environment=PATH=%h/go/bin:%h/.local/bin:%h/.cargo/bin:/usr/local/bin:/usr/bin:/bin
Restart=always
RestartSec=5s
KillSignal=SIGTERM
TimeoutStopSec=20s
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=default.target
EOF
	} >"$UNIT.new"
	mv -f "$UNIT.new" "$UNIT"
	say "== служба systemd --user semaagent${old_link:+ (провод $old_link)}"
	if [ "$START" = 1 ]; then
		if command -v systemctl >/dev/null 2>&1 && systemctl --user daemon-reload 2>/dev/null; then
			systemctl --user enable semaagent >/dev/null 2>&1 || true
			systemctl --user restart semaagent || die "служба не поднялась: journalctl --user -u semaagent"
			linger=$(loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null || true)
			if [ "$linger" != yes ]; then
				say "служба живёт, пока вы в системе; чтобы и без входа: sudo loginctl enable-linger $(id -un)"
			fi
		else
			say "systemd --user недоступен (нет сеанса человека: ssh без lingering, контейнер). Запустите сами:"
			say "  systemctl --user daemon-reload && systemctl --user enable --now semaagent"
			rc=1
		fi
	fi
fi

# --- итог -----------------------------------------------------------------

say ""
say "агент $version поставлен."
if ! has_sema; then
	if [ "$os" = darwin ]; then
		say "Подключите Сёму: окно подключения откроется само через минуту (значок у часов → «Подключить Сёму…»)."
		say "Адрес и код приглашения — в Сёме, «Настройки → Агенты → Пригласить»."
	else
		say "Подключите Сёму: код приглашения — в Сёме, «Настройки → Агенты → Пригласить»:"
		say "  $BIN -enroll <код> -sema <адрес Сёмы> -add"
	fi
fi
say "Обновления: агент — как выбрано на его экране в Сёме («по кнопке» или «сам»);"
if [ "$os" = darwin ]; then
	say "Меню агента обновляется автоматически, пока включено «Обновлять само»."
	say "Журнал: $STATE/agent.log"
else
	say "журнал: journalctl --user -u semaagent -f"
fi
exit "$rc"
