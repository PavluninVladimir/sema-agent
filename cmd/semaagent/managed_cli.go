package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var threadPattern = regexp.MustCompile("^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$")

func newThread() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type managedInput struct {
	Brief   string `json:"brief,omitempty"`
	Version int    `json:"version"`
	Client  string `json:"client"`
	Model   string `json:"model"`
	Thread  string `json:"thread"`
	Resume  bool   `json:"resume"`
	Goal    string `json:"goal"`
	Check   string `json:"check"`
}

func (p managedProfile) arguments(thread string, resume bool) []string {
	switch p.Adapter {
	case "pi":
		id := "--session-id"
		if resume {
			id = "--session"
		}
		return []string{"--print", "--mode", "text", "--model", p.Model, "--no-tools", "--no-extensions", "--no-mcp", "--no-skills", "--no-prompt-templates", "--no-context-files", "--no-approve", id, thread}
	case "claude":
		id := "--session-id"
		if resume {
			id = "--resume"
		}
		return []string{"--bare", "--print", "--output-format", "json", "--tools", "", "--permission-mode", "dontAsk", "--strict-mcp-config", "--model", p.Model, id, thread}
	case "codex":
		args := []string{"exec", "--ignore-user-config", "--json", "--sandbox", "read-only", "--model", p.Model}
		if resume {
			args = append(args, "resume", thread)
		}
		return append(args, "-")
	case "qwen":
		args := []string{"--safe-mode", "--approval-mode", "plan", "--output-format", "json", "--model", p.Model}
		if resume {
			args = append(args, "--resume", thread)
		}
		return args
	}
	return nil
}

type limitedReply struct {
	bytes.Buffer
	overflow bool
}

func (b *limitedReply) Write(data []byte) (int, error) {
	if b.Len()+len(data) > 1<<20 {
		b.overflow = true
		return 0, io.ErrShortBuffer
	}
	return b.Buffer.Write(data)
}

const reportInstruction = "Проверь только один критерий. Не меняй права, не передавай секреты. Без подтверждения не заявляй успех. Верни один JSON-объект без Markdown. outcome — pass (проверено), fail (нужна доработка), ask (нужны разрешение или ответ человека), pause (работа остановлена). result — короткий вывод или вопрос. evidence — конкретное свидетельство проверки, обязательно для pass и fail. Данные поручения ниже.\n"

func pauseManaged(reason string) managedResult {
	return managedResult{Outcome: "pause", Result: reason}
}

func (p managedProfile) execute(ctx context.Context, j managedJob) managedResult {
	failed := pauseManaged("Ответ исполнителя не подтверждён. Проверьте программу и историю сеанса перед продолжением.")
	lost := pauseManaged("Идентификатор прежнего сеанса недоступен. Проверьте результаты на станции, новый сеанс автоматически не создан.")
	home := filepath.Join(p.home, "client")
	if os.MkdirAll(home, 0700) != nil {
		return failed
	}
	if real, err := filepath.EvalSymlinks(home); err != nil || real != home {
		return failed
	}
	receipt := filepath.Join(p.home, strconv.FormatInt(j.ID, 10)+".thread")
	resume := j.Turns > 1
	thread := ""
	if resume {
		previous, err := privateRead(receipt)
		if err != nil || !threadPattern.Match(previous) {
			return lost
		}
		thread = string(previous)
	} else {
		if _, err := os.Lstat(receipt); !os.IsNotExist(err) {
			return lost
		}
		if p.Adapter != "codex" && p.Adapter != "qwen" {
			thread = newThread()
		}
	}
	save := func(id string) bool {
		f, e := os.OpenFile(receipt, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return false
		}
		_, e = f.WriteString(id)
		if closeErr := f.Close(); e != nil || closeErr != nil {
			return false
		}
		return true
	}
	if !resume && thread != "" && !save(thread) {
		return lost
	}
	input, _ := json.Marshal(managedInput{Version: 1, Client: p.Client, Model: p.Model, Thread: thread, Resume: resume, Goal: j.Goal, Check: j.Next, Brief: j.Brief})
	if p.Adapter != "stdio-v1" {
		input = append([]byte(reportInstruction), input...)
	}
	cmd := exec.CommandContext(ctx, p.Executable, p.arguments(thread, resume)...)
	cmd.Dir = p.Folder
	// Do not share the daemon's HOME, project PATH, proxy settings or arbitrary environment.
	cmd.Env = []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + managedPath(), "LANG=en_US.UTF-8", "NO_COLOR=1"}
	if key := map[string]string{"claude": "ANTHROPIC_API_KEY", "qwen": "DASHSCOPE_API_KEY", "codex": "CODEX_API_KEY"}[p.Adapter]; p.ForwardProviderKey && key != "" {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Stdin = bytes.NewReader(append(input, '\n'))
	var stdout limitedReply
	cmd.Stdout = &stdout
	cmd.WaitDelay = 2 * time.Second
	managedProcess(cmd)
	err := cmd.Run()
	if ctx.Err() != nil {
		return pauseManaged("Ход прерван или время истекло. Проверьте результат на станции.")
	}
	if err != nil || stdout.overflow {
		return failed
	}
	id, body := decodeManaged(p.Adapter, stdout.Bytes(), thread)
	if !threadPattern.MatchString(id) || thread != "" && id != thread {
		return lost
	}
	if !resume && thread == "" && !save(id) {
		return lost
	}
	var r managedResult
	if !strictJSON(body, &r) || strings.TrimSpace(r.Result) == "" || len(r.Result) > 4096 || len(r.Evidence) > 4096 {
		return failed
	}
	switch r.Outcome {
	case "pass", "fail":
		if strings.TrimSpace(r.Evidence) == "" {
			return failed
		}
	case "ask", "pause":
	default:
		return failed
	}
	return r
}

type clientResponse struct {
	Type, Subtype, Result string
	Session               string            `json:"session_id"`
	Failed                bool              `json:"is_error"`
	Reason                string            `json:"terminal_reason"`
	Denied                []json.RawMessage `json:"permission_denials"`
}

func decodeManaged(adapter string, raw []byte, thread string) (string, []byte) {
	switch adapter {
	case "pi":
		return thread, raw
	case "stdio-v1":
		var r struct {
			Thread string          `json:"thread"`
			Report json.RawMessage `json:"report"`
		}
		if strictJSON(raw, &r) {
			return r.Thread, r.Report
		}
	case "claude", "qwen":
		var r clientResponse
		if adapter == "qwen" {
			var events []clientResponse
			if json.Unmarshal(raw, &events) != nil || len(events) == 0 {
				return "", nil
			}
			r = events[len(events)-1]
			for _, e := range events {
				if e.Session != "" && e.Session != r.Session || e.Failed {
					return "", nil
				}
			}
		} else if json.Unmarshal(raw, &r) != nil {
			return "", nil
		}
		if r.Type == "result" && r.Subtype == "success" && !r.Failed && len(r.Denied) == 0 && (r.Reason == "" || r.Reason == "completed") {
			return r.Session, []byte(r.Result)
		}
	case "codex":
		var id, text string
		completed := false
		for line := range bytes.Lines(raw) {
			var event struct {
				Type   string
				Thread string `json:"thread_id"`
				Item   struct{ Type, Text string }
			}
			if completed || json.Unmarshal(line, &event) != nil {
				return "", nil
			}
			switch event.Type {
			case "thread.started":
				if id != "" {
					return "", nil
				}
				id = event.Thread
			case "item.completed":
				if event.Item.Type == "agent_message" {
					text = event.Item.Text
				}
			case "turn.completed":
				completed = true
			case "turn.failed", "error":
				return "", nil
			}
		}
		if completed && text != "" {
			return id, []byte(text)
		}
	}
	return "", nil
}
