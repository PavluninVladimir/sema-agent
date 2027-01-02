package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

const (
	historyMethod     = "память.history.v1"
	historyCursorFile = "history-import-cursors.json"
	historyLineLimit  = 1024 * 1024
	historyTextLimit  = 64 * 1024
	historyBatchLimit = 450 * 1024
	historyBatchCount = 100
)

type historySession struct {
	ID, CWD, Model, Agent string
}

type historyMessage struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Text string `json:"text"`
	At   string `json:"at,omitempty"`
}

type historyScanState struct {
	// Only acknowledgement offsets keyed by an opaque session fingerprint
	// go on disk. A renamed archive with the same session reuses its cursor.
	cursors   map[string]int64
	unchanged map[string]historyFileStamp
}

type historyFileStamp struct {
	size     int64
	mtime    time.Time
	settings string
}

type historyRecord struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	CWD       string `json:"cwd"`
	Model     string `json:"model"`
	Timestamp string `json:"timestamp"`
	Payload   struct {
		ID       string `json:"id"`
		CWD      string `json:"cwd"`
		Type     string `json:"type"`
		Model    string `json:"model"`
		Message  string `json:"message"`
		Phase    string `json:"phase"`
		Name     string `json:"name"`
		ExitCode *int   `json:"exit_code"`
	} `json:"payload"`
	Message struct {
		Role     string          `json:"role"`
		ToolName string          `json:"toolName"`
		IsError  bool            `json:"isError"`
		Model    string          `json:"model"`
		Content  json.RawMessage `json:"content"`
	} `json:"message"`
}

type historyReader struct {
	*bufio.Reader
	offset int64
}

// next returns one complete JSONL record. A writer may have appended only
// part of the last line. That line is retried at the same offset next time.
func (r *historyReader) next() ([]byte, int64, error) {
	offset := r.offset
	var line []byte
	size := 0
	for {
		part, err := r.ReadSlice('\n')
		size += len(part)
		if size <= historyLineLimit {
			line = append(line, part...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return nil, offset, err
		}
		r.offset += int64(size)
		if size > historyLineLimit {
			line = nil
		}
		return line, offset, nil
	}
}

func decodeHistorySession(line []byte, agent string) (historySession, bool) {
	var record historyRecord
	if !utf8.Valid(line) || json.Unmarshal(line, &record) != nil {
		return historySession{}, false
	}
	session := historySession{Agent: agent}
	switch {
	case agent == "Codex" && record.Type == "session_meta":
		session.ID, session.CWD, session.Model = record.Payload.ID, record.Payload.CWD, record.Payload.Model
	case agent == "Pi" && record.Type == "session":
		session.ID, session.CWD, session.Model = record.ID, record.CWD, record.Model
	default:
		return historySession{}, false
	}
	if session.ID == "" || len(session.ID) > 128 || !memoryRequestPath(session.CWD) {
		return historySession{}, false
	}
	if session.Model == "" || len(session.Model) > 128 {
		session.Model = "unknown"
	}
	return session, true
}

func decodeHistoryMessage(line []byte, session historySession, offset int64) (historyMessage, bool) {
	var record historyRecord
	if !utf8.Valid(line) || json.Unmarshal(line, &record) != nil {
		return historyMessage{}, false
	}
	msg := historyMessage{At: record.Timestamp}
	if _, err := time.Parse(time.RFC3339Nano, msg.At); err != nil {
		msg.At = ""
	}
	switch {
	case session.Agent == "Codex" && record.Type == "event_msg":
		switch record.Payload.Type {
		case "user_message":
			msg.Role = "user"
		case "exec_command_end":
			msg.Role = "action"
			msg.Text = historyToolStatus("exec_command", record.Payload.ExitCode)
		case "agent_message":
			if record.Payload.Phase != "" && record.Payload.Phase != "final_answer" {
				return historyMessage{}, false
			}
			msg.Role = "assistant"
		default:
			return historyMessage{}, false
		}
		if msg.Role != "action" {
			msg.Text = record.Payload.Message
		}
	case session.Agent == "Codex" && record.Type == "response_item" &&
		(record.Payload.Type == "function_call" || record.Payload.Type == "custom_tool_call"):
		msg.Role = "action"
		msg.Text = historyToolStatus(record.Payload.Name, nil)
	case session.Agent == "Pi" && record.Type == "message":
		msg.Role = record.Message.Role
		if msg.Role == "toolResult" {
			status := 0
			if record.Message.IsError {
				status = 1
			}
			msg.Role = "action"
			msg.Text = historyToolStatus(record.Message.ToolName, &status)
			break
		}
		if msg.Role != "user" && msg.Role != "assistant" {
			return historyMessage{}, false
		}
		if json.Unmarshal(record.Message.Content, &msg.Text) != nil {
			var parts []struct{ Type, Text string }
			if json.Unmarshal(record.Message.Content, &parts) != nil {
				return historyMessage{}, false
			}
			var texts []string
			for _, part := range parts {
				if part.Type == "text" {
					texts = append(texts, part.Text)
				}
			}
			msg.Text = strings.Join(texts, "\n")
		}
	default:
		return historyMessage{}, false
	}
	if blockedHistoryMessage(msg.Text) {
		return historyMessage{}, false
	}
	id := record.ID
	if id == "" || len(id) > 128 {
		id = strconv.FormatInt(offset, 10)
	}
	msg.ID = digest(session.ID + "\x00" + msg.Role + "\x00" + id)
	return msg, true
}

func blockedHistoryMessage(text string) bool {
	if strings.TrimSpace(text) == "" || len(text) > historyTextLimit || containsMemoryCredential(text) {
		return true
	}
	for _, marker := range []string{
		"<environment_context>", "<permissions instructions>", "<developer_instructions>", "# AGENTS.md instructions",
		"<system-instructions>", "<system-reminder>", "<user-prompt-submit-hook>", "<subagent_notification>",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func historyToolStatus(name string, code *int) string {
	switch name {
	case "read", "write", "edit", "bash", "grep", "find", "ls", "apply_patch",
		"exec_command", "write_stdin", "functions.exec", "web.run":
	default:
		name = "tool"
	}
	if code == nil {
		return name + " · запрошено"
	}
	if *code != 0 {
		return name + " · ошибка"
	}
	return name + " · выполнено"
}

func configuredHistoryTarget(settings semas.FolderSettings, cwd string) (path, route, primary string, ok bool) {
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", "", "", false
	}
	root := gitRoot(real)
	for path = real; ; path = filepath.Dir(path) {
		route = settings.Map[path]
		if route != "" {
			ids := semas.CodeProfiles(route)
			if len(ids) == 0 || settings.History[path] != route {
				return "", "", "", false
			}
			return path, route, ids[0], true
		}
		if path == root || path == filepath.Dir(path) {
			return "", "", "", false
		}
	}
}

func clientHistoryRoots() map[string][]string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	piHome := os.Getenv("PI_CODING_AGENT_DIR")
	if piHome == "" {
		piHome = filepath.Join(home, ".pi", "agent")
	}
	return map[string][]string{
		"Codex": {filepath.Join(codexHome, "sessions"), filepath.Join(codexHome, "archived_sessions")},
		"Pi":    {filepath.Join(piHome, "sessions")},
	}
}

func (f *fleet) runHistoryImport(ctx context.Context) {
	state := historyScanState{
		cursors:   map[string]int64{},
		unchanged: map[string]historyFileStamp{},
	}
	cursorFile := filepath.Join(f.home, historyCursorFile)
	if body, err := os.ReadFile(cursorFile); err == nil {
		// If cursor data is damaged, stop instead of re-importing the history.
		if json.Unmarshal(body, &state.cursors) != nil || state.cursors == nil {
			return
		}
	} else if !os.IsNotExist(err) {
		return
	}
	roots := clientHistoryRoots()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		f.scanHistory(ctx, &state, roots)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (f *fleet) scanHistory(ctx context.Context, state *historyScanState, roots map[string][]string) {
	settings, err := semas.ReadFolderSettings(f.home)
	if err != nil || len(settings.History) == 0 {
		return
	}
	body, err := json.Marshal(settings)
	if err != nil {
		return
	}
	configStamp := digest(string(body))
	for agent, dirs := range roots {
		for _, dir := range dirs {
			_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil || !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
					return nil
				}
				info, err := entry.Info()
				if err != nil {
					return nil
				}
				stamp := historyFileStamp{size: info.Size(), mtime: info.ModTime(), settings: configStamp}
				if state.unchanged[path] != stamp && f.importHistoryFile(ctx, state, settings, path, agent, info.Size()) {
					state.unchanged[path] = stamp
				}
				return nil
			})
		}
	}
}

func (f *fleet) importHistoryFile(ctx context.Context, state *historyScanState, settings semas.FolderSettings, file, agent string, size int64) bool {
	input, err := os.Open(file)
	if err != nil {
		return false
	}
	defer input.Close()
	reader := historyReader{Reader: bufio.NewReaderSize(input, 32*1024)}
	line, _, err := reader.next()
	if err != nil {
		return false
	}
	session, ok := decodeHistorySession(line, agent)
	if !ok {
		return true
	}
	path, route, primary, ok := configuredHistoryTarget(settings, session.CWD)
	if !ok {
		return true
	}
	wire, err := f.pinnedCodeConn(primary)
	if err != nil || !wire.conn.Live() || roleFromIdentity(wire.s.ID.Role, true) != RoleResident {
		return false
	}
	key := digest(agent + "\x00" + session.ID + "\x00" + path + "\x00" + primary)
	if cursor := state.cursors[key]; cursor > reader.offset {
		if cursor >= size {
			return true
		}
		if _, err := input.Seek(cursor, io.SeekStart); err != nil {
			return false
		}
		reader.Reset(input)
		reader.offset = cursor
	}
	ticket, ok := f.historyTicket(ctx, wire, path, route, session)
	if !ok {
		return false
	}
	for {
		batchStart := reader.offset
		batch := make([]historyMessage, 0, historyBatchCount)
		batchBytes := 0
		finished := false
		for len(batch) < historyBatchCount && batchBytes < historyBatchLimit && reader.offset-batchStart < 4*historyLineLimit {
			if ctx.Err() != nil {
				return false
			}
			line, offset, err := reader.next()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					return false
				}
				finished = true
				break
			}
			if msg, ok := decodeHistoryMessage(line, session, offset); ok {
				raw, _ := json.Marshal(msg)
				if batchBytes+len(raw)+1 > historyBatchLimit && len(batch) != 0 {
					if _, err = input.Seek(offset, io.SeekStart); err != nil {
						return false
					}
					reader.Reset(input)
					reader.offset = offset
					break
				}
				batch = append(batch, msg)
				batchBytes += len(raw) + 1
			}
		}
		if len(batch) > 0 {
			if !f.historyRouteCurrent(path, route, wire) {
				return false
			}
			var reply struct {
				Accepted bool `json:"accepted"`
			}
			delivery, cancel := context.WithTimeout(ctx, 15*time.Second)
			raw, err := wire.conn.Call(delivery, historyMethod, map[string]any{
				"op": "import", "ticket": ticket, "messages": batch,
			})
			cancel()
			if err != nil || json.Unmarshal(raw, &reply) != nil || !reply.Accepted {
				return false
			}
		}
		if reader.offset > state.cursors[key] && !state.saveCursor(f.home, key, reader.offset) {
			return false
		}
		if finished {
			return true
		}
		if len(batch) > 0 {
			ticket, ok = f.historyTicket(ctx, wire, path, route, session)
			if !ok {
				return false
			}
		}
	}
}

func (s *historyScanState) saveCursor(home, key string, offset int64) bool {
	old, exists := s.cursors[key]
	s.cursors[key] = offset
	body, err := json.Marshal(s.cursors)
	if err == nil {
		err = writeHistoryCursor(home, body)
	}
	if err != nil {
		if exists {
			s.cursors[key] = old
		} else {
			delete(s.cursors, key)
		}
	}
	return err == nil
}

func writeHistoryCursor(home string, body []byte) error {
	file, err := os.CreateTemp(home, ".history-import-cursors-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(body)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(home, historyCursorFile))
}

func (f *fleet) historyRouteCurrent(path, route string, wire *wire) bool {
	settings, err := semas.ReadFolderSettings(f.home)
	if err != nil || settings.Map[path] != route || settings.History[path] != route {
		return false
	}
	ids := semas.CodeProfiles(route)
	if len(ids) == 0 {
		return false
	}
	current, err := f.pinnedCodeConn(ids[0])
	return err == nil && current == wire
}

func (f *fleet) historyTicket(ctx context.Context, wire *wire, path, route string, session historySession) (string, bool) {
	if !f.historyRouteCurrent(path, route, wire) {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := wire.conn.Call(ctx, historyMethod, map[string]string{
		"op": "preflight", "path": path, "agent": session.Agent,
		"model": session.Model, "session": session.ID,
	})
	var reply struct {
		Ticket string `json:"ticket"`
	}
	if err != nil || json.Unmarshal(raw, &reply) != nil || reply.Ticket == "" || len(reply.Ticket) > 1024 {
		return "", false
	}
	return reply.Ticket, true
}
