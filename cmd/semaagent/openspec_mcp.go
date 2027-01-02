package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func openSpecWorkingDirectory() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	if root := gitRoot(wd); root != "" {
		wd = root
	}
	repo, err := openSpecRepo(wd)
	if err != nil {
		return ""
	}
	return repo
}

func openSpecTool() tool {
	return tool{
		Name: openSpecToolName,
		Desc: "Локальное поручение Замысла или прежнего плана по явной просьбе пользователя. Папка берётся из сеанса. status без аргументов профиля выявляет единственную активную область. Для выдачи укажите возвращённые profile и project. claim без id и revision берёт следующий утверждённый пункт. Работайте только при run=true. Для pass, fail или pause укажите id, revision, attempt, итог и свидетельство проверок. Используйте тот же сеанс. Утверждение и приёмку выполняет владелец в Сёме на Mac.",
		Schema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"operation"},
			"properties": map[string]any{
				"operation": map[string]any{"type": "string", "enum": []string{"status", "claim", "pass", "fail", "pause"}},
				"profile":   map[string]any{"type": "string"}, "project": map[string]any{"type": "string"},
				"id": map[string]any{"type": "string"}, "revision": map[string]any{"type": "string"},
				"attempt": map[string]any{"type": "string"},
				"result":  map[string]any{"type": "string"}, "evidence": map[string]any{"type": "string"},
			},
		},
	}
}

func zamyselTool() tool {
	t := openSpecTool()
	t.Name = zamyselToolName
	return t
}

// Данные каталога никогда не поступают из arguments. Прокси обрабатывает
// этот инструмент сам, поэтому никакой клиент сокета или провода не может
// выбрать себе рабочую папку через tools/call.
func planExecutor(client string) string {
	switch client {
	case "Codex":
		return "codex"
	case "Claude Code":
		return "claude"
	case "Pi":
		return "pi"
	default:
		if knownExecutor(client) {
			return strings.ToLower(client)
		}
		return ""
	}
}

func (s *server) runOpenSpecTool(sess *session, args map[string]any) (string, error) {
	if s.dev == nil || sess == nil || sess.openSpecRepo == "" || sess.turn == "" || planExecutor(sess.executor) == "" {
		return "", errors.New("откройте поддерживаемый локальный сеанс MCP в папке проекта")
	}
	for key, val := range args {
		switch key {
		case "operation", "profile", "project", "id", "revision", "attempt", "result", "evidence":
			if _, ok := val.(string); !ok {
				return "", fmt.Errorf("ожидалась строка в поле %s", key)
			}
		default:
			return "", fmt.Errorf("неизвестное поле %s", key)
		}
	}
	req := openSpecRequest{
		clientExecutor: planExecutor(sess.executor), Repo: sess.openSpecRepo, Profile: str(args, "profile"), Project: str(args, "project"),
		Operation: str(args, "operation"), ID: str(args, "id"), Revision: str(args, "revision"),
		Attempt: str(args, "attempt"), Result: str(args, "result"), Evidence: str(args, "evidence"),
	}
	action := "Локальные поручения OpenSpec · " + req.Profile + " · " + req.Project
	if err := s.dev.authorize(context.Background(), sess.client, req.Repo, action); err != nil {
		return "", err
	}
	res, err := runOpenSpec(filepath.Dir(s.dev.dir), req, sess.turn)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(res)
	return string(data), err
}

func openSpecProxyRequest(req request) bool {
	if req.Method != "tools/call" {
		return false
	}
	var p struct{ Name string }
	return json.Unmarshal(req.Params, &p) == nil && isPlanTool(p.Name)
}
