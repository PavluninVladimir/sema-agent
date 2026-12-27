"""Сравнить полные файлы и MCP на задачах поиска известных точек изменения."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
from tokenizers import Tokenizer

root = Path(__file__).resolve().parents[1]
spec = json.loads(Path(sys.argv[2]).read_bytes())
spec.update(padding=None, truncation=None)
tok = Tokenizer.from_str(json.dumps(spec))
if hasattr(tok, "compile"):
    tok = tok.compile()

def count(s):
    return len(tok.encode(s, add_special_tokens=False).ids)

cases = {
    "workroot": ["WorkRoot", "gitRoot"],
    "managed_cli": ["decodeManaged", "pauseManaged"],
    "managed": ["managedProfiles", "privateRead"],
    "mcp": ["savedWeek", "loadSavings"],
    "executor_stop": ["stopHandshake", "registerStop"],
    "memory": ["memoryCallWait", "memoryNote"],
    "hook": ["sessionStartText", "transcriptTail"],
    "knowledge": ["cardPlaces", "attachKnowledge"],
    "principles": ["parsePrinciples", "umbrellaResolver"],
}
assert count("prompt " * 5000) >= 5000
with tempfile.TemporaryDirectory() as home:
    data = Path(home) / "development"
    data.mkdir()
    (data / "settings.json").write_text(json.dumps(dict(Root=str(root), Budget=3000, Port=11434)))
    with subprocess.Popen([sys.argv[1], "-home", home], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True) as p:
        try:
            baseline = selected = unique = 0
            for file, symbols in cases.items():
                path = f"cmd/semaagent/{file}.go"
                full = (root / path).read_text()
                unique += count(full)
                for symbol in symbols:
                    args = dict(path=str(root), file=path, symbol=symbol)
                    req = dict(jsonrpc="2.0", id=1, method="tools/call", params=dict(name="code_slice", arguments=args))
                    p.stdin.write(json.dumps(req)+"\n")
                    p.stdin.flush()
                    res = json.loads(p.stdout.readline())["result"]
                    text = res["content"][0]["text"]
                    assert not res.get("isError") and symbol in text and path in text, text[:120]
                    baseline += count(full)
                    selected += count(text)
                    print(symbol, count(full), count(text))
            print("full", baseline, "unique", unique, "selected", selected)
        finally:
            p.terminate()
