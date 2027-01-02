package desk

import (
	"encoding/json"
	"errors"
)

// MemoryRequest is a local request to configure a folder's memory.
type MemoryRequest struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Client string `json:"client"`
}

func (d *Desk) SetMemoryRequests(requests []MemoryRequest) {
	d.mu.Lock()
	d.state.MemoryRequests = requests
	d.mu.Unlock()
	d.push()
}

func (d *Desk) fromMemoryRequestHelper(line []byte) bool {
	var msg struct {
		Kind     string `json:"вид"`
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}
	if json.Unmarshal(line, &msg) != nil || msg.Kind != "memory_request_decision" {
		return false
	}
	d.mu.Lock()
	decide := d.actions.MemoryRequestDecision
	d.mu.Unlock()
	err := errors.New("запросы папок недоступны")
	if decide != nil {
		err = decide(msg.ID, msg.Decision)
	}
	result := map[string]any{
		"вид": "memory_request_result", "id": msg.ID, "decision": msg.Decision, "ok": err == nil,
	}
	if err != nil {
		result["error"] = err.Error()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.in != nil {
		_ = d.write(result)
	}
	return true
}
