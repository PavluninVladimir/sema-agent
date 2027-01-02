package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const projectPasswordToolName = "project_password_create"
const projectPasswordConfig = "desk-mcp.json"

var validDeskSpace = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type deskMCPConfig struct {
	Application string `json:"application"`
	Space       string `json:"space"`
}

func projectPasswordTool() tool {
	return tool{
		Name: projectPasswordToolName,
		Desc: "По явной просьбе пользователя предложить открыть защищённую форму создания пароля для проекта текущего репозитория. Только на Mac с настроенным MCP приложения. Подтверждение и ввод пароля выполняет владелец в приложении. Не передавайте пароль в вызове инструмента, чат или память.",
		Schema: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
	}
}

func projectPasswordRequest(req request) bool {
	var params struct{ Name string }
	return req.Method == "tools/call" && json.Unmarshal(req.Params, &params) == nil &&
		params.Name == projectPasswordToolName
}

func readDeskMCPConfig(home string) (deskMCPConfig, error) {
	var cfg deskMCPConfig
	invalid := errors.New("Настройте подключение к Сёме на Mac в desk-mcp.json в папке агента и включите MCP в нужном пространстве приложения.")
	file, err := os.OpenFile(filepath.Join(home, projectPasswordConfig), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return cfg, invalid
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return cfg, invalid
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Getuid() {
		return cfg, invalid
	}
	dec := json.NewDecoder(io.LimitReader(file, 8193))
	dec.DisallowUnknownFields()
	if dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF || !validDeskSpace.MatchString(cfg.Space) {
		return deskMCPConfig{}, invalid
	}
	app := cfg.Application
	suffix := string(filepath.Separator) + filepath.Join("Contents", "MacOS", "sema-desk")
	if !filepath.IsAbs(app) || filepath.Clean(app) != app || !strings.HasSuffix(app, ".app"+suffix) {
		return deskMCPConfig{}, invalid
	}
	canonical, err := filepath.EvalSymlinks(app)
	if err != nil || canonical != app {
		return deskMCPConfig{}, invalid
	}
	info, err = os.Lstat(app)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Mode().Perm()&0100 == 0 {
		return deskMCPConfig{}, invalid
	}
	owner, ok = info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 && int(owner.Uid) != os.Getuid() {
		return deskMCPConfig{}, invalid
	}
	return cfg, nil
}

func (s *server) runProjectPasswordTool(sess *session, args map[string]any) (string, error) {
	if len(args) != 0 {
		return "", errors.New("Форма открытия пароля не принимает аргументы.")
	}
	if s.dev == nil || sess == nil || sess.deskMCPDir == "" || sess.turn == "" || planExecutor(sess.executor) == "" {
		return "", errors.New("Откройте локальный сеанс MCP в зарегистрированном репозитории проекта.")
	}
	cfg, err := readDeskMCPConfig(filepath.Dir(s.dev.dir))
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := requestProjectPasswordForm(ctx, cfg, sess.deskMCPDir); err != nil {
		return "", err
	}
	return "Запрос передан. Подтвердите открытие формы и введите пароль только в Сёме на Mac.", nil
}

func requestProjectPasswordForm(ctx context.Context, cfg deskMCPConfig, cwd string) error {
	const requests = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"desk_open","arguments":{"view":"project-password"}}}
`
	failed := errors.New("Запрос формы отклонён. Проверьте привязку текущего репозитория и MCP нужного пространства в Сёме на Mac.")
	cmd := exec.CommandContext(ctx, cfg.Application, "--mcp", cfg.Space)
	cmd.Dir = cwd
	cmd.Stdin = strings.NewReader(requests)
	cmd.Stderr = io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return failed
	}
	const limit = 64 << 10
	output, readErr := io.ReadAll(io.LimitReader(stdout, limit+1))
	if len(output) > limit {
		_ = cmd.Process.Kill()
	}
	if err := cmd.Wait(); err != nil || readErr != nil || len(output) > limit {
		return failed
	}
	for line := range bytes.SplitSeq(output, []byte{'\n'}) {
		var reply struct {
			ID     int
			Result *struct {
				IsError *bool `json:"isError"`
			}
		}
		if json.Unmarshal(line, &reply) == nil && reply.ID == 2 && reply.Result != nil &&
			reply.Result.IsError != nil && !*reply.Result.IsError {
			return nil
		}
	}
	return failed
}
