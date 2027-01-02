package main

// Сервер MCP агента: тот же JSON-RPC, что у Сёмы, но живёт на машине с
// файлами. Говорит двумя ртами сразу: stdio — для агента разработки,
// запустившего его процессом, и сокет в домашней папке — для обёрток и
// хуков. Пул языковых серверов у них общий.
//
// Сетевого рта нет: он остался с тех пор, когда Сёма ходил к агенту по
// HTTP с токеном. Сейчас он ходит по своему проводу, а второй путь
// только расширял бы поверхность — и требовал секрета в настройках.

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/lsp"
)

type request struct {
	StopBinding string          `json:"semaStop,omitempty"`
	JSONRPC     string          `json:"jsonrpc"`
	ID          json.RawMessage `json:"id"`
	Method      string          `json:"method"`
	Params      json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`

	codeRead  *codeMeasurement
	sentBytes int64
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// tool — инструмент агента.
type tool struct {
	Name   string
	Desc   string
	Schema map[string]any
	Run    func(args map[string]any) (string, error)
}

type server struct {
	dev           *studio
	stops         stopRegistry
	tools         []tool
	pool          *lsp.Pool
	sema          memoryCaller // провод к Сёме; nil — работаем в одиночку
	mu            sync.Mutex
	saved         savings
	store         string // файл со счётом, чтобы перезапуск не обнулял пользу
	codeStatsFile string
	// knowledgeWait — сколько карточка ждёт приложение из памяти Сёмы;
	// ноль — умолчание knowledgeWaitDefault
	knowledgeWait    time.Duration
	principles       principlesKeeper
	memoryOffLogs    map[[2]string]time.Time
	memoryAreaAlerts map[[4]string]time.Time
	memoryAreaNotice func(key, path, client string)
}

// savings — счёт непрочитанного: без цифр польза не отличается от веры.
// Итог нарастающий, а рядом — строка на день: по одному числу «за всё
// время» не видно, стали ли карточки спрашивать после подсказки в хуке.
type savings struct {
	Calls int `json:"calls"`
	Lines int `json:"saved_lines"`
	Cards int `json:"card_lines"`
	// WithKnowledge — карточек с приложением из памяти Сёмы: по этой доле
	// видно, доходит ли знание до агентов, а не только оглавления
	WithKnowledge int                   `json:"with_knowledge"`
	Days          map[string]daySavings `json:"days,omitempty"`
}

type daySavings struct {
	Calls         int `json:"calls"`
	Lines         int `json:"saved_lines"`
	WithKnowledge int `json:"with_knowledge"`
}

// savingsKeepDays — сколько дней держать разбивку; неделя замера
// укладывается с запасом.
const savingsKeepDays = 30

func (s *server) note(cardLines, savedLines int, knowledge bool) {
	s.mu.Lock()
	s.saved.Calls++
	s.saved.Cards += cardLines
	s.saved.Lines += savedLines
	if knowledge {
		s.saved.WithKnowledge++
	}
	if s.saved.Days == nil {
		s.saved.Days = map[string]daySavings{}
	}
	day := time.Now().Format("2006-01-02")
	d := s.saved.Days[day]
	d.Calls++
	d.Lines += savedLines
	if knowledge {
		d.WithKnowledge++
	}
	s.saved.Days[day] = d
	cut := time.Now().AddDate(0, 0, -savingsKeepDays).Format("2006-01-02")
	for k := range s.saved.Days {
		if k < cut {
			delete(s.saved.Days, k)
		}
	}
	snapshot, path := s.saved, s.store
	s.mu.Unlock()
	if path == "" {
		return
	}
	// счёт живёт между запусками: перезапуск агента — не повод обнулять
	// пользу, которую он уже принёс
	if raw, err := json.Marshal(snapshot); err == nil {
		_ = os.WriteFile(path, raw, 0o600)
	}
}

// loadSavings — поднять счёт с прошлого запуска. Нет файла или он битый —
// начинаем с нуля, это не ошибка.
func (s *server) loadSavings(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store = path
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var got savings
	if json.Unmarshal(raw, &got) == nil {
		s.saved = got
	}
}

func (s *server) savedNow() savings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saved
}

// savedWeek — сумма за последние семь дней по дневным строкам.
func (s savings) savedWeek() daySavings {
	cut := time.Now().AddDate(0, 0, -7).Format("2006-01-02")
	var w daySavings
	for k, d := range s.Days {
		if k >= cut {
			w.Calls += d.Calls
			w.Lines += d.Lines
			w.WithKnowledge += d.WithKnowledge
		}
	}
	return w
}

func (s *server) byName(name string) *tool {
	for i := range s.tools {
		if s.tools[i].Name == name {
			return &s.tools[i]
		}
	}
	return nil
}

// session — состояние одного разговора: кто на том конце. Для памяти это
// важно: потребитель ищется по паре «кто спрашивает плюс папка», и Claude
// Code с Codex в одной папке — разные потребители с разными сессиями.
type session struct {
	client, executor, turn, stop, openSpecRepo string
	deskMCPDir                                 string
	localCodeEdit                              bool
}

func (s *server) handle(req request, sess *session) *response {
	ok := func(v any) *response { return &response{JSONRPC: "2.0", ID: req.ID, Result: v} }
	fail := func(code int, msg string) *response {
		return &response{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: code, Message: msg}}
	}
	switch req.Method {
	case desktopFoldersMethod:
		f, available := s.sema.(*fleet)
		if !available || s.dev == nil || s.dev.desk == nil {
			return fail(-32000, "локальное меню агента недоступно")
		}
		var payload desktopFoldersInput
		if len(req.Params) > 1<<20 || json.Unmarshal(req.Params, &payload) != nil {
			return fail(-32602, "неверный список папок Сёмы на Mac")
		}
		if err := f.publishDesktopFolders(s.dev.desk, payload); err != nil {
			return fail(-32000, err.Error())
		}
		return ok(true)
	case stopMethod:
		if sess == nil || sess.turn != "" {
			return ok("")
		}
		return ok(s.takeStop(req.Params))
	case "initialize":
		var p struct {
			ClientInfo struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		}
		if json.Unmarshal(req.Params, &p) == nil && sess != nil {
			sess.client = clientName(p.ClientInfo.Name)
			sess.executor = executorClient(p.ClientInfo.Name)
			s.stops.clear(sess.turn)
			sess.turn = rand.Text()
			sess.stop = ""
			if stopClient(sess.executor) && threadPattern.MatchString(req.StopBinding) {
				sess.stop = req.StopBinding
			}
		}
		return ok(map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "Сёма-агент", "version": "1"},
		})
	case "notifications/initialized", "initialized":
		return nil
	case "resources/list", "resources/templates/list", "prompts/list":
		// ресурсов и подсказок у агента нет; Codex спрашивает их при каждом
		// старте, и отказ «неизвестный метод» ложится ему в журнал ошибкой
		return ok(map[string]any{"resources": []any{}, "resourceTemplates": []any{}, "prompts": []any{}})
	case "tools/list":
		var list []map[string]any
		for _, t := range s.tools {
			list = append(list, map[string]any{
				"name": t.Name, "description": t.Desc, "inputSchema": t.Schema,
			})
		}
		return ok(map[string]any{"tools": list})
	case studioPermissionMethod:
		if s.dev == nil || s.dev.menuSocket != "" {
			return fail(-32000, "меню разрешений недоступно")
		}
		var p studioPermissionArgs
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail(-32602, "аргументы не разобраны")
		}
		client := desk.AnonymousPermissionClient
		if name := strings.TrimSpace(p.Client); name != "" && name != client {
			client = "Панель разработки · " + name
		}
		ctx, cancel := context.WithDeadline(context.Background(), time.UnixMilli(p.Deadline))
		defer cancel()
		if ctx.Err() != nil || !s.dev.allowContext(ctx, client, p.Path, p.Action) {
			return fail(-32000, "доступ не разрешён")
		}
		return ok(true)
	case codeEditMethod, codeSaveMethod:
		if s.dev == nil || sess == nil || !sess.localCodeEdit || sess.client != "" {
			return fail(-32000, "редактирование доступно только через локальный CLI")
		}
		var args codeEditArgs
		if decodeCodeEditJSON(req.Params, &args) != nil {
			return fail(-32602, "неверные параметры редактирования")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
		defer cancel()
		result, err := s.dev.editCode(ctx, args, req.Method == codeSaveMethod)
		if err != nil {
			return fail(-32000, err.Error())
		}
		return ok(result)
	case codeProjectMethod:
		if s.dev == nil {
			return fail(-32000, "чтение кода недоступно")
		}
		var p codeProjectArgs
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail(-32602, "аргументы не разобраны")
		}
		result, err := s.dev.readCodeProject(context.Background(), p)
		if err != nil {
			return fail(-32000, err.Error())
		}
		return ok(result)
	case "memory/note":
		// заметка в открытую сессию: её шлёт хук после каждого ответа,
		// инструментом MCP она не была никогда
		var p struct {
			Path   string `json:"path"`
			Text   string `json:"text"`
			Client string `json:"client"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail(-32602, "аргументы не разобраны")
		}
		if err := checkMemoryWrite("note", map[string]any{"path": p.Path, "client": p.Client, "text": p.Text}); err != nil {
			return fail(-32602, err.Error())
		}
		if sess != nil && sess.client != "" {
			p.Client = sess.client
		}
		p.Path = memoryCallRoot(s.sema, p.Path, p.Client)
		if router, routed := s.sema.(*fleet); routed {
			route, _, err := router.memoryRoute(p.Path, p.Client)
			if errors.Is(err, errDefaultMemoryNeedsFolder) {
				if router.memoryRequests != nil {
					router.memoryRequests.record(p.Path, p.Client)
				}
				return ok(map[string]any{"ok": false, "skipped": "папке не назначена локальная память"})
			}
			if err != nil {
				return fail(-32000, err.Error())
			}
			if route == noCodeMemory {
				return ok(map[string]any{"ok": false, "skipped": "локальный режим", "warning": "Заметка не записана. " + memoryOffNotice})
			}
		}
		if s.dev != nil {
			client := desk.AnonymousPermissionClient
			if sess != nil && sess.client != "" {
				client = sess.client
			} else if p.Client != "" {
				client = "Хук · " + p.Client
			}
			if err := s.dev.authorize(context.Background(), client, p.Path, "Запись заметки в память"); err != nil {
				return fail(-32000, "доступ не разрешён")
			}
		}
		// хуки не видны ни в журнале Сёмы, ни агенту разработки: единственное
		// место, где видно, что хук вообще пришёл, — журнал демона
		if err := memoryNote(s.sema, p.Path, p.Client, p.Text, hookWait); err != nil {
			log.Printf("заметка от «%s» в %s не дошла: %v", p.Client, p.Path, err)
			return fail(-32000, err.Error())
		}
		log.Printf("заметка от «%s» в %s: %d знаков", p.Client, p.Path, len([]rune(p.Text)))
		return ok(map[string]any{"ok": true})
	case "tools/call":
		var p struct {
			Name string         `json:"name"`
			Args map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail(-32602, "аргументы не разобраны")
		}
		if err := checkMemoryWrite(p.Name, p.Args); err != nil {
			return ok(map[string]any{"content": []map[string]string{{"type": "text", "text": err.Error()}}, "isError": true})
		}
		t := s.byName(p.Name)
		if t == nil {
			return fail(-32601, "нет такого инструмента: "+p.Name)
		}
		if p.Name == projectPasswordToolName {
			text, err := s.runProjectPasswordTool(sess, p.Args)
			if err != nil {
				return ok(map[string]any{"content": []map[string]string{{"type": "text", "text": err.Error()}}, "isError": true})
			}
			return ok(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}})
		}
		if isPlanTool(p.Name) {
			text, err := s.runOpenSpecTool(sess, p.Args)
			if err != nil {
				return ok(map[string]any{"content": []map[string]string{{"type": "text", "text": err.Error()}}, "isError": true})
			}
			return ok(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}})
		}
		// память спрашивают от имени того, кто на том конце: области
		// выданы паре «агент разработки плюс папка», и подменять его
		// именем агента значило бы слить всех в одного. Карточкам
		// имя нужно по той же причине: приложение к ним берётся из памяти
		if p.Name == "executor_capabilities" {
			p.Args = map[string]any{}
		}
		// В локальных хуках без initialize агент указан явно. После initialize
		// имя берётся из сеанса. Старые названия областей памяти остаются прежними.
		if p.Name == executorName || p.Name == "executor_capabilities" {
			delete(p.Args, "client")
			if sess != nil && sess.executor != "" {
				if p.Args == nil {
					p.Args = map[string]any{}
				}
				p.Args["client"] = sess.executor
				if p.Name == executorName {
					p.Args["session"] = sess.turn
				} else if sess.stop != "" {
					p.Args["continuation"] = true
				}
			}
		} else if sess != nil && sess.client != "" {
			if p.Args == nil {
				p.Args = map[string]any{}
			}
			p.Args["client"] = sess.client
		}
		if p.Args == nil {
			p.Args = map[string]any{}
		}
		p.Args[permissionClientKey] = desk.AnonymousPermissionClient
		if sess != nil && sess.client != "" {
			p.Args[permissionClientKey] = sess.client
		}
		var before *semalink.Conn
		if p.Name == executorName && sess != nil && sess.stop != "" && str(p.Args, "operation") != "status" {
			s.stops.clear(sess.turn)
			before = s.stopConn(str(p.Args, "path"))
		}
		var codeRead *codeMeasurement
		if p.Name == "context" || p.Name == "code_slice" {
			codeRead = &codeMeasurement{}
			p.Args[codeMeasurementKey] = codeRead
		}
		text, err := t.Run(p.Args)
		if before != nil && err == nil {
			s.registerStop(sess, str(p.Args, "path"), str(p.Args, "operation"), text, before)
		}
		// старт сессии — повод сверить принципы из CLAUDE.md: файл мог
		// измениться с прошлого раза. В фоне, хук ждать не должен
		if p.Name == "memory_session_start" {
			client := str(p.Args, "client")
			path := memoryCallRoot(s.sema, str(p.Args, "path"), client)
			_, hook := p.Args[hookArg]
			var handled bool
			text, err, handled = s.reportDefaultMemoryStart(path, client, text, err, hook)
			if !handled && err == nil {
				s.principlesMaybe(path, client, consentClient(p.Args))
			}
		}
		// обращения к памяти видны в журнале демона: кто, за чем, из какой
		// папки и чем кончилось — иначе «Codex пользуется памятью» нечем
		// ни подтвердить, ни опровергнуть
		if isMemoryTool(p.Name) {
			who, _ := p.Args["client"].(string)
			if errors.Is(err, errMemoryOff) {
				root := WorkRoot(str(p.Args, "path"))
				if s.logMemoryOff(root, who, time.Now()) {
					log.Printf("память: %s от «%s» в %s — %s", p.Name, who, root, memoryOffNotice)
				}
				if p.Name == "code_knowledge" || p.Name == "memory_recall" {
					return ok(map[string]any{"content": []map[string]string{{"type": "text", "text": memoryOffNotice}}, "skipped": "local-memory-disabled"})
				}
			} else if err != nil {
				log.Printf("память: %s от «%s» в %v — отказ: %v", p.Name, who, p.Args["path"], err)
			} else {
				log.Printf("память: %s от «%s» в %v — %d знаков", p.Name, who, p.Args["path"], len([]rune(text)))
			}
		}
		if err != nil {
			return ok(map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}}, "isError": true,
			})
		}
		resp := ok(map[string]any{"content": []map[string]any{{"type": "text", "text": text}}})
		resp.codeRead, resp.sentBytes = codeRead, int64(len(text))
		return resp
	}
	return fail(-32601, "неизвестный метод "+req.Method)
}

// serveStdio — вход для клиентов MCP: JSON-RPC построчно.
func (s *server) serveStdio(in io.Reader, out io.Writer) {
	r := bufio.NewReaderSize(in, 1<<20)
	enc := json.NewEncoder(out)
	cwd, _ := os.Getwd()
	sess := &session{openSpecRepo: openSpecWorkingDirectory(), deskMCPDir: cwd}
	for {
		line, err := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var req request
			if json.Unmarshal(line, &req) == nil {
				if resp := s.handle(req, sess); resp != nil {
					_ = s.writeResponse(enc, resp)
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func str(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func num(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

func schema(props map[string]string, required ...string) map[string]any {
	p := map[string]any{}
	for name, desc := range props {
		p[name] = map[string]any{"type": "string", "description": desc}
	}
	return map[string]any{"type": "object", "properties": p, "required": required}
}

// savingsPath — где лежит счёт сэкономленного.
func savingsPath(home string) string {
	if home == "" {
		return ""
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return ""
	}
	return filepath.Join(home, "savings.json")
}

// clientName — человеческое имя агента разработки. Совпадать с прежними
// именами обязательно: области памяти выданы «Claude Code» и «Codex», и
// новое написание отрезало бы их от собственных записей.
func clientName(name string) string {
	switch canonical := executorClient(name); canonical {
	case "Claude Code", "Codex", "Cursor":
		return canonical
	}
	return strings.TrimSpace(name)
}
