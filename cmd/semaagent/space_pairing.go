package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"sort"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
)

const (
	spaceListMethod    = "обмен.устройства"
	spaceInviteMethod  = "обмен.пригласить"
	spaceReceiveMethod = "обмен.приглашение"
)

var errSpaceTarget = errors.New("устройство недоступно через агента")

type pairingDevice struct {
	Address string `json:"address"`
	Name    string `json:"name"`
}
type pairingList struct {
	Devices []pairingDevice `json:"devices"`
}
type pairApproval func(context.Context, desk.PermissionScope) bool

// Только локальная пара, зарегистрированная для пространства. Обычная
// удалённая Сёма не может запросить список остальных подключений.
func desktopSource(s semas.Sema) bool {
	a, e := netip.ParseAddrPort(s.Link)
	return e == nil && a.Addr().String() == "127.0.0.1" && a.Port() != 0 && s.Key != "" &&
		s.Addr == "http://"+s.Link && s.ID.Name == "Mac-Desktop" && s.ID.Root != "" &&
		roleFromIdentity(s.ID.Role, true) == RoleResident
}

func pairingAddress(root string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(root))) }

func (f *fleet) pairingDevices(src semas.Sema, sourceConn *semalink.Conn) map[pairingDevice]*semalink.Conn {
	f.mu.Lock()
	defer f.mu.Unlock()
	source := f.wires[src.Key]
	if source == nil || source.conn != sourceConn || !sourceConn.Live() || !desktopSource(source.s) || source.s.ID.Root != src.ID.Root {
		return nil
	}
	counts := map[string]int{}
	for _, w := range f.wires {
		counts[w.s.ID.Root]++
	}
	if counts[src.ID.Root] != 1 {
		return nil
	}
	out := map[pairingDevice]*semalink.Conn{}
	for _, w := range f.wires {
		s := w.s
		if s.ID.Root == "" || s.ID.Root == src.ID.Root || counts[s.ID.Root] != 1 || roleFromIdentity(s.ID.Role, true) != RoleResident || !w.conn.Live() {
			continue
		}
		u, e := url.Parse(s.Addr)
		if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			continue
		}
		name := u.Host
		if desktopSource(s) {
			name = "Сёма на этом Mac"
		}
		out[pairingDevice{pairingAddress(s.ID.Root), name}] = w.conn
	}
	return out
}

func (f *fleet) enableSpacePairing(c *semalink.Conn, s semas.Sema, approve pairApproval) {
	if !desktopSource(s) || approve == nil {
		return
	}
	c.Handle(spaceListMethod, func(_ context.Context, _ json.RawMessage) (any, error) {
		devices := f.pairingDevices(s, c)
		if devices == nil {
			return nil, errSpaceTarget
		}
		result := pairingList{Devices: make([]pairingDevice, 0, len(devices))}
		for dev := range devices {
			result.Devices = append(result.Devices, dev)
		}
		sort.Slice(result.Devices, func(i, j int) bool {
			a, b := result.Devices[i], result.Devices[j]
			if a.Name == b.Name {
				return a.Address < b.Address
			}
			return a.Name < b.Name
		})
		return result, nil
	})
	c.Handle(spaceInviteMethod, f.spaceInviteHandler(c, s, approve))
}

func (f *fleet) spaceInviteHandler(c *semalink.Conn, s semas.Sema, approve pairApproval) semalink.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var in struct{ Address, Code string }
		if len(raw) > 8192 || json.Unmarshal(raw, &in) != nil || len(in.Code) > 4096 {
			return nil, errSpaceTarget
		}
		body, err := base64.RawURLEncoding.DecodeString(in.Code)
		var v struct {
			V       int
			Node    struct{ Address string }
			Expires int64
		}
		from := pairingAddress(s.ID.Root)
		if err != nil || json.Unmarshal(body, &v) != nil || v.V != 1 || v.Node.Address != from || v.Expires <= time.Now().Unix() {
			return nil, errSpaceTarget
		}
		for device, target := range f.pairingDevices(s, c) {
			if device.Address != in.Address {
				continue
			}
			scope := desk.PermissionScope{OnceOnly: true, Client: "Сёма на Mac", Root: s.Dir, Action: "Подключить другую Сёму", Profile: "pair:" + from + ":" + device.Address, Destination: device.Name}
			if !approve(ctx, scope) {
				return nil, errors.New("агент не получил подтверждение подключения")
			}
			// За время показа меню обе стороны могли переподключиться или сменить ключи.
			if ctx.Err() != nil || time.Now().Unix() >= v.Expires || f.pairingDevices(s, c)[device] != target {
				return nil, errSpaceTarget
			}
			delivery, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			result, err := target.Call(delivery, spaceReceiveMethod, map[string]string{"from": from, "code": in.Code})
			var reply struct {
				Joined bool   `json:"joined"`
				ID     string `json:"id"`
			}
			// Ответы удалённого узла (в том числе текст ошибок) не передаём целиком:
			// они могут содержать приглашение.
			if err != nil || json.Unmarshal(result, &reply) != nil || !reply.Joined || len(reply.ID) != 36 {
				return nil, spaceDeliveryError(err)
			}
			return reply, nil
		}
		return nil, errSpaceTarget
	}
}

// Возвращаем только известные причины, не копируем ответ удалённой Сёмы.
func spaceDeliveryError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("space_pair_timeout")
	}
	if err != nil && err.Error() == "Сёма не отвечает на «обмен.приглашение»: агенту доступны память и уведомления" {
		return errors.New("space_pair_unsupported")
	}
	return errors.New("вторая Сёма не приняла приглашение. Проверьте версию и разрешение обмена")
}
