package main

import (
	"encoding/json"
	"os/exec"
	"strings"
)

// Имена нужны для подписи сеанса. Разрешение проверяет Сёма на своём конце провода.
type adapter struct {
	name, binary string
	aliases      []string
}

var adapters = []adapter{
	{"Pi", "pi", []string{"pi-coding-agent", "@mariozechner/pi-coding-agent", "pi coding agent", "pi-mcp-adapter"}},
	{"Claude Code", "claude", []string{"claude-code", "claude", "claude-ai", "claude-code-cli", "claude-desktop-code"}},
	{"Qwen Code", "qwen", []string{"qwen", "qwen-code", "qwen-code-cli", "@qwen-code/qwen-code"}},
	{"Codex", "codex", []string{"codex-cli", "codex_cli_rs", "codex-mcp-client", "codex-mcp-client-rs", "codex desktop", "codex cli"}},
	{"Cursor", "cursor", []string{"cursor-agent", "cursor-vscode"}},
	{"Gemini CLI", "gemini", []string{"gemini-cli", "@google/gemini-cli"}},
	{"OpenCode", "opencode", []string{"opencode-cli"}},
}

func knownExecutor(name string) bool {
	for _, a := range adapters {
		if name == a.name {
			return true
		}
	}
	return false
}

func executorClient(name string) string {
	name = strings.TrimSpace(name)
	for _, a := range adapters {
		if strings.EqualFold(name, a.name) {
			return a.name
		}
		for _, alias := range a.aliases {
			if strings.EqualFold(name, alias) {
				return a.name
			}
		}
	}
	return name
}

type executorInfo struct {
	Name          string `json:"name"`
	Detected      bool   `json:"cliDetected"`
	Current       bool   `json:"current"`
	ManagedStart  bool   `json:"managedStart"`
	ManagedAttach bool   `json:"managedAttach"`
	AutoContinue  bool   `json:"autoContinue"`
}

func executorCatalog(find func(string) (string, error)) tool {
	return tool{
		Name: "executor_capabilities", Desc: "Исполнители на станции. Показывает текущий MCP-клиент, наличие программ и ограничения запуска. Ничего не запускает.",
		Schema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Run: func(args map[string]any) (string, error) {
			current := str(args, "client")
			found := false
			auto := args["continuation"] == true && stopClient(current)
			note := "В текущем MCP-сеансе автоматическое продолжение недоступно. Для управляемого запуска настройте профиль станции и откройте «Задачи» в Сёме. Наличие команды не даёт прав."
			if auto {
				note = "Сеанс привязан для одноразового продолжения через executor-stop. Нужен подключённый Stop-хук. После pass или fail для следующего шага дождитесь события Stop."
			}
			list := make([]executorInfo, 0, len(adapters)+1)
			for _, a := range adapters {
				_, err := find(a.binary)
				list = append(list, executorInfo{Name: a.name, Detected: err == nil, Current: current == a.name, AutoContinue: auto && current == a.name})
				found = found || current == a.name
			}
			if !found && current != "" {
				list = append(list, executorInfo{Name: "Другой клиент MCP", Current: true})
			}
			data, err := json.Marshal(struct {
				Version  int            `json:"version"`
				Adapters []executorInfo `json:"adapters"`
				Note     string         `json:"note"`
			}{1, list, note})
			return string(data), err
		},
	}
}

func localCatalog() tool { return executorCatalog(exec.LookPath) }
