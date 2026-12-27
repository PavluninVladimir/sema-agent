package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const canExecutor = "поручения"
const executorName = "executor_task"

// Отдельная способность станции. Проект передаёт местная обёртка, имя берётся
// из initialize. Дальше работает обычный маршрут папки к выдавшей права Сёме.
func executorTool(conn memoryCaller) tool {
	txt := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	number := map[string]any{"type": "integer", "minimum": 1}
	node := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"role"}, "properties": map[string]any{
		"role":      map[string]any{"type": "string", "enum": []string{"design", "implement", "test", "review", "fix"}},
		"model":     txt("Назначенная модель в текущем клиенте. Не даёт прав на запуск"),
		"after":     map[string]any{"type": "array", "items": number, "description": "Номера предыдущих обязательных шагов, начиная с 1"},
		"component": txt("Компонент интерфейса"), "screens": map[string]any{"type": "array", "items": txt("Экран")},
		"test": txt("Тест"), "scenario": txt("Пользовательский сценарий"), "requirement": txt("Требование"), "decision": txt("Архитектурное решение"),
	}}
	return tool{Name: executorName, Desc: "Совместное поручение по явному запросу пользователя. create создаёт план с критериями checks и устойчивым request, status читает его. Для claim и отчёта нужна текущая revision. Соблюдайте назначение brief, модель и остаток ходов remaining. Если назначенная модель недоступна, верните ask. Выполнять шаг разрешено только при run=true в ответе claim. pass и fail требуют result и evidence, ask и pause останавливают работу. Не передавайте секреты, стенограммы или исходные файлы.",
		Schema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"operation"}, "properties": map[string]any{
			"operation": map[string]any{"type": "string", "enum": []string{"create", "status", "claim", "pass", "fail", "ask", "pause"}},
			"request":   txt("Постоянный идентификатор команды создания в проекте"), "goal": txt("Цель поручения"),
			"plan": map[string]any{"type": "object", "description": "При создании. По одному назначению на критерий. Без nodes шаги идут по порядку.", "additionalProperties": false, "properties": map[string]any{
				"budget": number, "build": txt("Версия проверяемой сборки"), "nodes": map[string]any{"type": "array", "items": node},
			}},
			"checks": map[string]any{"type": "array", "items": txt("Проверяемый шаг"), "minItems": 1},
			"id":     number, "revision": number, "result": txt("Итог, вопрос владельцу или причина остановки"), "evidence": txt("Краткое свидетельство проверки без личных данных"),
		}},
		Run: func(args map[string]any) (string, error) {
			if conn == nil || str(args, "client") == "" || str(args, "path") == "" {
				return "", errors.New("подключите станцию и откройте MCP в папке проекта")
			}
			if !knownExecutor(str(args, "client")) {
				return "", errors.New("для этого клиента нет адаптера поручений")
			}
			ctx, cancel := context.WithTimeout(context.Background(), memoryWait)
			defer cancel()
			start := time.Now()
			raw, err := conn.Call(ctx, canExecutor+".v1", args)
			if err != nil {
				if ctx.Err() != nil || time.Since(start) >= memoryWait {
					return "", errors.New("нет ответа. Сначала запросите status или повторите create с прежним request")
				}
				return "", err
			}
			var status struct {
				ID, Revision int64
				State        string
			}
			if json.Unmarshal(raw, &status) != nil || status.ID <= 0 || status.Revision <= 0 || status.State == "" {
				return "", errors.New("Сёма не подтвердил состояние поручения")
			}
			return string(raw), nil
		}}
}
