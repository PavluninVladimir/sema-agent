package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/PavluninVladimir/sema-agent/internal/opsindex"
)

type approvalEntry struct {
	ID       string `json:"id"`
	Revision string `json:"revision"`
	Task     string `json:"task"`
	Events   int    `json:"events"`
}

type openSpecRequest struct {
	Batch []approvalEntry `json:"batch,omitempty"`

	Operation      string   `json:"operation"`
	Repo           string   `json:"repo"`
	Project        string   `json:"project"`
	Profile        string   `json:"profile"`
	ID             string   `json:"id"`
	Revision       string   `json:"revision"`
	ExpectedStatus string   `json:"expectedStatus,omitempty"`
	Attempt        string   `json:"attempt"`
	Task           string   `json:"task"`
	Result         string   `json:"result"`
	Evidence       string   `json:"evidence"`
	Title          string   `json:"title"`
	Name           string   `json:"name"`
	Goal           string   `json:"goal"`
	Criteria       []string `json:"criteria"`
	Tasks          []string `json:"tasks"`
	Decision       string   `json:"decision"`
	Files          []string `json:"files"`
	Executor       string   `json:"executor"`
	clientExecutor string
}

type openSpecItem struct {
	opsindex.Item
	Status    string   `json:"status"`
	Result    string   `json:"result,omitempty"`
	Evidence  string   `json:"evidence,omitempty"`
	Feedback  string   `json:"feedback,omitempty"`
	Stale     bool     `json:"stale,omitempty"`
	CanAccept bool     `json:"canAccept"`
	Attempt   string   `json:"attempt,omitempty"`
	Task      string   `json:"task,omitempty"`
	History   []string `json:"history,omitempty"`
}

type openSpecResponse struct {
	Items   []openSpecItem `json:"items"`
	Project string         `json:"project,omitempty"`
	Profile string         `json:"profile,omitempty"`
	Run     bool           `json:"run"`
	Error   string         `json:"error,omitempty"`
}

type openSpecAttempt struct {
	Attempt  string
	Result   string
	Evidence string
	Decision string
}

type openSpecAssignment struct {
	Repo, Project, Profile, Revision, Task string
	Status, Session, Attempt               string
	Result, Evidence                       string
	Feedback                               string `json:"feedback,omitempty"`
	History                                []openSpecAttempt
	Events                                 []string `json:"events,omitempty"`
}

type openSpecStore map[string]openSpecAssignment

const openSpecToolName = "openspec_task"
const zamyselToolName = "zamysel_task"

func isPlanTool(name string) bool { return name == openSpecToolName || name == zamyselToolName }

func openSpecRepo(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("укажите абсолютный путь к папке проекта")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("путь проекта должен быть папкой")
	}
	return canonical, nil
}

func (a openSpecAssignment) matches(req openSpecRequest, item opsindex.Item, session string) bool {
	return a.Profile == req.Profile && a.Project == req.Project &&
		(session == "" || a.inWorkFolder(req.Repo, item))
}

func (a openSpecAssignment) inWorkFolder(repo string, item opsindex.Item) bool {
	if a.Repo == repo {
		return true
	}
	relative, err := filepath.Rel(repo, a.Repo)
	return item.Root == repo && err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (req openSpecRequest) matchesExecutor(item opsindex.Item) bool {
	return item.Executor == "" || req.clientExecutor == item.Executor
}

func openSpecScope(req openSpecRequest, store openSpecStore, items []opsindex.Item) (openSpecRequest, error) {
	for _, item := range items {
		a := store[item.ID]
		if !req.matchesExecutor(item) || a.Profile == "" || (a.Status == "done" || a.Status == "open") || !a.inWorkFolder(req.Repo, item) || item.Done {
			continue
		}
		if req.Profile != "" && (req.Profile != a.Profile || req.Project != a.Project) {
			return req, errors.New("в этой папке несколько областей OpenSpec, укажите профиль и проект")
		}
		req.Project, req.Profile = a.Project, a.Profile
	}
	return req, nil
}

func openSpecCLI(home string, in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(io.LimitReader(in, 128<<10))
	dec.DisallowUnknownFields()
	var req openSpecRequest
	err := dec.Decode(&req)
	var res openSpecResponse
	if err == nil {
		if dec.Decode(new(any)) != io.EOF {
			err = errors.New("ожидался один JSON-запрос OpenSpec")
		}
	}
	if err == nil {
		res, err = runOpenSpec(home, req, "")
	}
	if err != nil {
		res.Error = err.Error()
	}
	if res.Items == nil {
		res.Items = []openSpecItem{}
	}
	return json.NewEncoder(out).Encode(res)
}

// Очередь принадлежит локальному агенту. Один файл блокировки для всех
// профилей не позволяет выдать один пункт двум владельцам на этой машине.
func runOpenSpec(home string, req openSpecRequest, session string) (openSpecResponse, error) {
	res := openSpecResponse{Items: []openSpecItem{}}
	allowed := []string{"list", "create", "check", "approve", "cancel", "accept", "rework"}
	if req.Operation == "check_batch" || req.Operation == "approve_batch" {
		if session != "" || len(req.Batch) == 0 || len(req.Batch) > 16 || !strings.HasPrefix(req.Project, "tasks:personal@") || req.Project == "tasks:personal@" {
			return res, errors.New("недопустимый пакет утверждения")
		}
		allowed = append(allowed, req.Operation)
	} else if len(req.Batch) > 0 {
		return res, errors.New("неожиданный пакет")
	}
	if session != "" {
		allowed = []string{"status", "claim", "pass", "fail", "pause"}
	}
	if !slices.Contains(allowed, req.Operation) {
		return res, errors.New("операция OpenSpec недоступна на этом входе")
	}
	discover := session != "" && req.Operation == "status" && req.Profile == "" && req.Project == ""
	if (!discover && strings.TrimSpace(req.Profile) == "") || len(req.Project) > 1024 || len(req.Profile) > 256 ||
		len(req.Task) > 256 || len(req.Result) > 32<<10 || len(req.Evidence) > 32<<10 {
		return res, errors.New("укажите профиль и проверьте размер полей поручения")
	}
	repo, err := openSpecRepo(req.Repo)
	if err != nil {
		return res, err
	}
	if session != "" && repo != req.Repo {
		return res, errors.New("рабочая папка сеанса изменилась")
	}
	req.Repo = repo
	if req.Operation == "create" {
		if req.Title == "" {
			req.Title = req.Name
		}
		items, err := opsindex.Create(repo, req.Title, req.Goal, req.Criteria, req.Tasks, opsindex.PlanMetadata{
			Decision: req.Decision, Files: req.Files, Executor: req.Executor,
		})
		if err != nil {
			return res, err
		}
		res.Project, res.Profile = req.Project, req.Profile
		for _, item := range items {
			res.Items = append(res.Items, openSpecView(item, openSpecAssignment{}))
		}
		return res, nil
	}

	if err := os.MkdirAll(home, 0700); err != nil {
		return res, err
	}
	path := filepath.Join(home, "openspec-queue.json")
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return res, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return res, err
	}

	store := openSpecStore{}
	data, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(data, &store); err != nil || store == nil {
			return res, errors.New("локальная очередь OpenSpec повреждена")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	items, err := opsindex.List(req.Repo)
	if err != nil {
		return res, err
	}
	if len(req.Batch) > 0 {
		return applyApprovalBatch(path, req, store, items)
	}
	if discover {
		req, err = openSpecScope(req, store, items)
		if err != nil {
			return res, err
		}
		if req.Profile == "" {
			return res, nil
		}
	}
	res.Project, res.Profile = req.Project, req.Profile
	if req.Operation == "list" || req.Operation == "status" {
		return openSpecList(req, session, store, items), nil
	}
	if req.Operation == "claim" && req.ID == "" && req.Revision == "" {
		for _, item := range items {
			a := store[item.ID]
			if req.matchesExecutor(item) && a.matches(req, item, session) && a.Status == "running" && a.Session == session && a.Revision == item.Revision && !item.Done {
				view := openSpecView(item, a)
				view.Attempt = a.Attempt
				res.Items = append(res.Items, view)
				res.Run = true
				return res, nil
			}
		}
		for _, item := range items {
			a := store[item.ID]
			if req.matchesExecutor(item) && a.matches(req, item, session) && a.Status == "queued" && a.Revision == item.Revision && !item.Done {
				req.ID, req.Revision = item.ID, item.Revision
				break
			}
		}
		if req.ID == "" {
			return res, nil
		}
	}
	for _, item := range items {
		if item.ID != req.ID {
			continue
		}
		if req.Operation == "claim" && !req.matchesExecutor(item) {
			return res, errors.New("пункт назначен другому исполнителю")
		}
		assignment, found := store[item.ID]
		if found && !assignment.matches(req, item, session) {
			return res, errors.New("пункт закреплён за другой папкой, проектом или профилем")
		}
		if req.Revision == "" || req.Revision != item.Revision {
			return res, errors.New("редакция пункта изменилась, обновите список OpenSpec")
		}
		if req.ExpectedStatus != "" && openSpecView(item, assignment).Status != req.ExpectedStatus {
			return res, errors.New("статус пункта изменился, обновите список Замысла")
		}
		check := req.Operation == "check"
		if check {
			req.Operation = "approve"
		}
		next, err := applyOpenSpec(req, item, assignment, session)
		if err != nil {
			return res, err
		}
		if check {
			res.Items = append(res.Items, openSpecView(item, assignment))
			return res, nil
		}
		if next.Status != assignment.Status || next.Session != assignment.Session || next.Task != assignment.Task {
			history := assignment.timeline()
			next.Events = append(slices.Clone(history), openSpecEvent(req))
			store[item.ID] = next
			if err = saveOpenSpec(path, store); err != nil {
				return res, err
			}
		}
		if next.Status == "done" {
			item.Done = true
		}
		view := openSpecView(item, next)
		res.Run = req.Operation == "claim" && next.Status == "running" && next.Session == session
		if res.Run {
			view.Attempt = next.Attempt
		}
		res.Items = append(res.Items, view)
		return res, nil
	}
	return res, errors.New("выбранный пункт OpenSpec не найден")
}

func openSpecView(item opsindex.Item, a openSpecAssignment) openSpecItem {
	view := openSpecItem{Item: item, Status: a.Status, Result: a.Result, Evidence: a.Evidence, Feedback: a.Feedback, Task: a.Task, History: a.timeline()}
	view.Stale = a.Status != "" && a.Status != "open" && a.Revision != item.Revision
	view.CanAccept = a.Status == "review" && !view.Stale && len(a.History) > 0 && a.History[len(a.History)-1].Decision == "pass"
	if view.Status == "" {
		view.Status = "open"
	}
	if item.Done {
		view.Status = "done"
	}
	return view
}

func openSpecList(req openSpecRequest, session string, store openSpecStore, items []opsindex.Item) openSpecResponse {
	res := openSpecResponse{Items: []openSpecItem{}, Project: req.Project, Profile: req.Profile}
	for _, item := range items {
		a := store[item.ID]
		if !a.matches(req, item, session) {
			a = openSpecAssignment{}
		}
		if session != "" && (!req.matchesExecutor(item) || a.Status == "" || a.Status == "open" || a.Status == "running" && a.Session != session) {
			continue
		}
		res.Items = append(res.Items, openSpecView(item, a))
	}
	return res
}

func applyOpenSpec(req openSpecRequest, item opsindex.Item, a openSpecAssignment, session string) (openSpecAssignment, error) {
	unavailable := errors.New("операция недоступна в текущем состоянии поручения")
	if a.Status != "" && a.Status != "open" && a.Revision != item.Revision && req.Operation != "cancel" && req.Operation != "pause" {
		return a, errors.New("утверждённая редакция изменилась, сверка обязательна")
	}
	switch req.Operation {
	case "approve":
		if item.Done {
			return a, unavailable
		}
		if req.Task != "" && a.Task != "" && req.Task != a.Task {
			return a, errors.New("пункт уже связан с другой задачей")
		}
		if a.Status == "" || a.Status == "open" {
			a.Repo, a.Project, a.Profile, a.Revision, a.Status = req.Repo, req.Project, req.Profile, item.Revision, "queued"
		}
		if a.Task == "" {
			a.Task = req.Task
		}
	case "cancel":
		canReset := (a.Status == "running" && req.Result == "stopped") || (a.Status == "review" && a.Revision != item.Revision)
		if a.Status != "queued" && !canReset {
			return a, unavailable
		}
		a.Status, a.Session, a.Attempt, a.Result, a.Evidence = "open", "", "", "", ""
	case "claim":
		if item.Done || a.Status != "queued" && !(a.Status == "running" && a.Session == session) {
			return a, unavailable
		}
		if a.Status == "queued" {
			a.Status, a.Session, a.Attempt = "running", session, rand.Text()
		}
	case "pass", "fail", "pause":
		if a.Session != session || a.Attempt == "" || a.Attempt != req.Attempt || a.Status != "running" && a.Status != "review" {
			return a, unavailable
		}
		if strings.TrimSpace(req.Result) == "" || (req.Operation != "pause" && strings.TrimSpace(req.Evidence) == "") {
			return a, errors.New("приложите итог и свидетельство проверок")
		}
		if a.Status == "review" {
			if len(a.History) > 0 && a.History[len(a.History)-1].Decision == req.Operation && a.Result == req.Result && a.Evidence == req.Evidence {
				return a, nil
			}
			return a, unavailable
		}
		a.Status, a.Result, a.Evidence = "review", req.Result, req.Evidence
		a.History = append(a.History, openSpecAttempt{Attempt: a.Attempt, Result: req.Result, Evidence: req.Evidence, Decision: req.Operation})
	case "rework":
		if a.Status != "review" || item.Done {
			return a, unavailable
		}
		a.Status, a.Session, a.Attempt = "queued", "", ""
		a.Feedback = strings.TrimSpace(req.Result)
	case "accept":
		if a.Status == "done" && item.Done {
			return a, nil
		}
		if a.Status != "review" || len(a.History) == 0 || a.History[len(a.History)-1].Decision != "pass" {
			return a, errors.New("для приёмки нужен отчёт об успешной проверке")
		}
		if err := opsindex.Accept(req.Repo, item.ID, item.Revision); err != nil {
			return a, fmt.Errorf("приёмка OpenSpec: %w", err)
		}
		a.Status = "done"
	}
	return a, nil
}

func (a openSpecAssignment) timeline() []string {
	if len(a.Events) != 0 {
		return a.Events
	}
	var events []string
	for _, report := range a.History {
		events = append(events, openSpecEvent(openSpecRequest{
			Operation: report.Decision, Result: report.Result, Evidence: report.Evidence,
		}))
	}
	return events
}

func openSpecEvent(req openSpecRequest) string {
	switch req.Operation {
	case "approve":
		return "Пункт утверждён"
	case "cancel":
		return "Поручение отменено"
	case "claim":
		if req.clientExecutor != "" {
			return "Поручение выдано: " + req.clientExecutor
		}
		return "Поручение выдано"
	case "rework":
		if feedback := strings.TrimSpace(req.Result); feedback != "" {
			return "Возвращено на доработку: " + feedback
		}
		return "Возвращено на доработку"
	case "accept":
		return "Результат принят"
	}
	name := map[string]string{
		"pass": "Проверка пройдена", "fail": "Проверка не пройдена", "pause": "Работа остановлена",
	}[req.Operation]
	event := name + ": " + req.Result
	if req.Evidence != "" {
		event += "\nПроверки: " + req.Evidence
	}
	return event
}

func saveOpenSpec(path string, store openSpecStore) error {
	data, err := json.Marshal(store)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".openspec-queue-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Called under the same queue lock as single-card approval. Always reload the
// index on commit, including after a successful read-only check.
func applyApprovalBatch(path string, req openSpecRequest, store openSpecStore, items []opsindex.Item) (openSpecResponse, error) {
	res := openSpecResponse{Profile: req.Profile, Project: req.Project}
	index := make(map[string]opsindex.Item, len(items))
	for _, item := range items {
		index[item.ID] = item
	}
	seen := map[string]bool{}
	commit := req.Operation == "approve_batch"
	for _, entry := range req.Batch {
		if entry.ID == "" || seen[entry.ID] || len(entry.Task) > 256 || commit && entry.Task == "" {
			return openSpecResponse{}, errors.New("проверьте состав пакета")
		}
		seen[entry.ID] = true
		item, ok := index[entry.ID]
		if !ok || item.Done || entry.Revision == "" || item.Revision != entry.Revision {
			continue
		}
		a, found := store[item.ID]
		if found && !a.matches(req, item, "") || openSpecView(item, a).Status != "open" || len(a.timeline()) != entry.Events {
			continue
		}
		single := req
		single.Operation, single.ID, single.Revision, single.Task = "approve", entry.ID, entry.Revision, entry.Task
		next, err := applyOpenSpec(single, item, a, "")
		if err != nil {
			continue
		}
		if commit {
			next.Events = append(slices.Clone(a.timeline()), openSpecEvent(single))
			store[item.ID] = next
			a = next
		}
		res.Items = append(res.Items, openSpecView(item, a))
	}
	if commit && len(res.Items) > 0 {
		if err := saveOpenSpec(path, store); err != nil {
			return openSpecResponse{}, err
		}
	}
	return res, nil
}
