package main

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Проверка до отправки ввода. В Сёму идут только папка, клиент и модель.
type memoryGateResult struct {
	Version int    `json:"version"`
	Allowed bool   `json:"allowed"`
	Context string `json:"context,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

const memoryGateUnavailable = "Память Сёмы недоступна. Проверьте агента, назначение папки и области на экране «Память → Области и доступ»."

func memoryGate(agent, home string, input io.Reader) memoryGateResult {
	var event struct {
		CWD   string `json:"cwd"`
		Model string `json:"model"`
	}
	if json.NewDecoder(io.LimitReader(input, 1<<20)).Decode(&event) != nil ||
		!defaultMemoryClient(agent) || !filepath.IsAbs(event.CWD) {
		return memoryGateResult{Version: 1, Reason: memoryGateUnavailable}
	}
	if strings.TrimSpace(event.Model) == "" {
		event.Model = "облако"
	}
	root := memoryWorkRoot(home, event.CWD, agent)
	conn, err := dialLocal(socketPath(home))
	if err != nil {
		return memoryGateResult{Version: 1, Reason: memoryGateUnavailable}
	}
	defer conn.Close()
	// Завершаем проверку отказом раньше дедлайна хуков Codex и Pi.
	ask := func(req any) (*response, error) { return conn.askWithin(req, 5*time.Second) }
	text, ok := callHookTool(ask, "memory_session_start", map[string]any{
		"path": root, "model": event.Model, "resume": true, "client": agent, hookArg: true,
	})
	if !ok {
		return memoryGateResult{Version: 1, Reason: memoryGateUnavailable}
	}
	result := readMemoryGate(text)
	if !result.Allowed {
		return result
	}
	// В контекст идёт только результат поиска с фильтрами выдачи для модели.
	// Ответ открытия сессии проверяет доступ, но может содержать старую сводку.
	recalled, ok := callHookTool(ask, "memory_recall", map[string]any{
		"path": root, "model": event.Model, "query": filepath.Base(root), "client": agent, hookArg: true,
	})
	if !ok {
		return memoryGateResult{Version: 1, Reason: memoryGateUnavailable}
	}
	return readGateRecall(recalled)
}

func readGateRecall(text string) memoryGateResult {
	text = strings.TrimSpace(text)
	switch {
	case text == "" || text == "Сёма ответил пусто." || text == memoryOffNotice:
		return memoryGateResult{Version: 1, Reason: memoryGateUnavailable}
	case strings.HasPrefix(text, "Области ") && strings.Contains(text, "закрыты для облачной модели"):
		return memoryGateResult{Version: 1, Reason: "Для этой модели области закрыты. Выберите доверенную модель или проверьте настройки «наружу» в Памяти."}
	case text == "В памяти ничего подходящего (или области не выданы).":
		text = "По рабочей папке в доступной памяти Сёмы пока ничего подходящего."
	}
	return memoryGateResult{Version: 1, Allowed: true, Context: text}
}

func readMemoryGate(text string) memoryGateResult {
	line, body, _ := strings.Cut(text, "\n")
	id, found := strings.CutPrefix(line, "session_id: ")
	session, err := strconv.ParseInt(id, 10, 64)
	body = strings.TrimSpace(body)
	switch {
	case strings.HasPrefix(body, noMemoryAreas):
		return memoryGateResult{Version: 1, Reason: "Выдайте области для этой папки и агента в «Память → Области и доступ»."}
	case strings.HasPrefix(body, "Память Сёмы: области ") && strings.Contains(body, "закрыты для облачной модели"):
		return memoryGateResult{Version: 1, Reason: "Для этой модели области закрыты. Выберите доверенную модель или проверьте настройки «наружу» в Памяти."}
	case !found || err != nil || session < 1 || body == "":
		return memoryGateResult{Version: 1, Reason: memoryGateUnavailable}
	}
	return memoryGateResult{Version: 1, Allowed: true, Context: body}
}
