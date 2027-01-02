#!/bin/sh
set -eu
dir=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/memory-gate" <<'STUB'
#!/bin/sh
cat > "$SEMA_GATE_TEST_INPUT"
printf '%s\n' "$SEMA_GATE_TEST_RESULT"
STUB
chmod +x "$tmp/memory-gate"
export SEMA_MEMORY_GATE_BIN="$tmp/memory-gate"
export SEMA_GATE_TEST_INPUT="$tmp/input"
payload='{"cwd":"/repo","model":"test","prompt":"confidential","transcript_path":"private.jsonl"}'
export SEMA_GATE_TEST_RESULT='{"version":1,"allowed":true,"context":"Память пока пуста."}'
out=$(printf '%s\n' "$payload" | "$dir/memory-gate.sh")
printf '%s\n' "$out" | jq -e '.hookSpecificOutput.additionalContext == "Память пока пуста."' > /dev/null
jq -e '.cwd == "/repo" and .model == "test" and (has("prompt") or has("transcript_path") | not)' "$tmp/input" > /dev/null
status=0
printf '%s\n' '{"cwd":"/repo","model":"test","prompt":"sema: память"}' | "$dir/memory-gate.sh" > "$tmp/out" 2> "$tmp/err" || status=$?
[ "$status" -eq 2 ]
grep -q 'Память Сёмы доступна' "$tmp/err"
for denied in '{"version":1,"allowed":false,"reason":"Проверьте доступ"}' '{}' 'invalid'; do
    export SEMA_GATE_TEST_RESULT="$denied"
    status=0
    printf '%s\n' "$payload" | "$dir/memory-gate.sh" > "$tmp/out" 2> "$tmp/err" || status=$?
    [ "$status" -eq 2 ]
    [ ! -s "$tmp/out" ]
done
export SEMA_MEMORY_GATE_BIN="$tmp/missing"
status=0
printf '%s\n' "$payload" | "$dir/memory-gate.sh" > "$tmp/out" 2> "$tmp/err" || status=$?
[ "$status" -eq 2 ]
