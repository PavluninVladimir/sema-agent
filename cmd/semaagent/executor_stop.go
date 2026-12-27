package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
)

const stopEnv = "SEMA_EXECUTOR_SESSION_ID"
const stopMethod = "sema/executorStop"

type stopKey struct{ Client, Session, Folder string }
type stopTicket struct {
	owner        string
	conn         *semalink.Conn
	id, revision int64
	until        time.Time
}
type stopRegistry struct {
	sync.Mutex
	entries map[stopKey]stopTicket
}

// Only the local stdio wrapper opts in. A tools/call argument cannot turn
// continuation on. The ID has to match the host session on the Stop event.
func stopHandshake(line []byte) []byte {
	var obj map[string]json.RawMessage
	if json.Unmarshal(line, &obj) != nil || obj == nil {
		return line
	}
	delete(obj, "semaStop")
	if id := os.Getenv(stopEnv); threadPattern.MatchString(id) {
		obj["semaStop"], _ = json.Marshal(id)
	}
	b, _ := json.Marshal(obj)
	return b
}
func stopClient(client string) bool { return client == "Codex" || client == "Claude Code" }

func (r *stopRegistry) clear(owner string) {
	if owner == "" {
		return
	}
	r.Lock()
	defer r.Unlock()
	for k, v := range r.entries {
		if v.owner == owner || time.Now().After(v.until) {
			delete(r.entries, k)
		}
	}
}

func (s *server) stopConn(folder string) *semalink.Conn {
	f, ok := s.sema.(*fleet)
	if !ok || !filepath.IsAbs(folder) {
		return nil
	}
	key, err := f.Route(map[string]any{"path": folder})
	if err != nil {
		return nil
	}
	return f.conn(key)
}

func (s *server) registerStop(sess *session, folder, op, text string, before *semalink.Conn) {
	if sess == nil || sess.stop == "" || (op != "pass" && op != "fail") || before == nil || s.stopConn(folder) != before {
		return
	}
	var j managedJob
	if json.Unmarshal([]byte(text), &j) != nil || j.ID <= 0 || j.Revision <= 0 || j.State != "executor_ready" || j.Run || j.Next == "" {
		return
	}
	r := &s.stops
	r.Lock()
	defer r.Unlock()
	if r.entries == nil {
		r.entries = make(map[stopKey]stopTicket)
	}
	k := stopKey{sess.executor, sess.stop, folder}
	r.entries[k] = stopTicket{sess.turn, before, j.ID, j.Revision, time.Now().Add(time.Minute)}
}

// Consume before doing IO. A concurrent Stop or a lost reply must never
// prompt twice. A status read grants no right to execute the next step.
func (s *server) takeStop(raw json.RawMessage) string {
	var k stopKey
	if !strictJSON(raw, &k) || !stopClient(k.Client) || !threadPattern.MatchString(k.Session) {
		return ""
	}
	r := &s.stops
	r.Lock()
	v, ok := r.entries[k]
	delete(r.entries, k)
	r.Unlock()
	if !ok || time.Now().After(v.until) || s.stopConn(k.Folder) != v.conn {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := v.conn.Call(ctx, canExecutor+".v1", map[string]any{"path": k.Folder, "client": k.Client, "operation": "status", "id": v.id})
	var j managedJob
	if err != nil || json.Unmarshal(reply, &j) != nil || j.ID != v.id || j.Revision != v.revision || j.State != "executor_ready" || j.Run || j.Next == "" {
		return ""
	}
	return fmt.Sprintf("Сёма ждёт следующий шаг поручения №%d. Проверьте executor_task status. Только для версии %d запросите claim, продолжайте лишь при run=true. При отказе остановитесь. Отправьте результат через executor_task.", v.id, v.revision)
}

func executorStop(home, client string, in io.Reader) string {
	id := os.Getenv(stopEnv)
	if !stopClient(client) || !threadPattern.MatchString(id) {
		return ""
	}
	var ev struct {
		Name    string `json:"hook_event_name"`
		ID      string `json:"session_id"`
		CWD     string `json:"cwd"`
		AgentID string `json:"agent_id"`
	}
	data, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil || json.Unmarshal(data, &ev) != nil || ev.Name != "Stop" || ev.ID != id || ev.AgentID != "" || !filepath.IsAbs(ev.CWD) {
		return ""
	}
	folder, err := filepath.EvalSymlinks(ev.CWD)
	if err != nil {
		return ""
	}
	c, err := dialLocal(socketPath(home))
	if err != nil {
		return ""
	}
	defer c.Close()
	_ = c.conn.SetDeadline(time.Now().Add(4 * time.Second))
	if err = c.enc.Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "method": stopMethod, "params": stopKey{client, id, folder}}); err != nil {
		return ""
	}
	line, err := c.readRaw()
	var reply struct {
		Result string `json:"result"`
	}
	if err != nil || json.Unmarshal(line, &reply) != nil {
		return ""
	}
	return reply.Result
}
