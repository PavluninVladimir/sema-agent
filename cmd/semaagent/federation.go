package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
)

const federationMethod = "обмен.v1"

// Агент читает только адреса запечатанного пакета. В сеть по адресу из
// запроса не выходит, разрешены только известные провода устройства.
func (f *fleet) federationHandler(source string) semalink.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		denied := errors.New("нет доступного маршрута обмена")
		var header struct {
			V    int
			From struct{ Address string }
			To   string
		}
		if len(raw) > 512<<10 || json.Unmarshal(raw, &header) != nil || header.V != 1 || header.From.Address != source || header.To == source {
			return nil, denied
		}
		f.mu.Lock()
		var target *semalink.Conn
		for _, w := range f.wires {
			if fmt.Sprintf("%x", sha256.Sum256([]byte(w.s.ID.Root))) != header.To {
				continue
			}
			if roleFromIdentity(w.s.ID.Role, true) != RoleResident || target != nil {
				f.mu.Unlock()
				return nil, denied
			}
			target = w.conn
		}
		f.mu.Unlock()
		if target == nil || !target.Live() {
			return nil, denied
		}
		out, err := target.Call(ctx, federationMethod, raw)
		if err != nil {
			return nil, denied
		}
		return out, nil
	}
}
func (f *fleet) enableFederation(c *semalink.Conn, root string) {
	c.Handle(federationMethod, f.federationHandler(fmt.Sprintf("%x", sha256.Sum256([]byte(root)))))
}
