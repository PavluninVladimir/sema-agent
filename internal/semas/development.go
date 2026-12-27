package semas

// DevelopmentRoute относится только к явно связанному проекту. Идентификаторы
// обозначают проверенные узлы (для Desk — конкретное пространство), не адреса
// соединений. Нулевое значение не даёт разрешения даже главному Сёме.
type DevelopmentRoute struct {
	Desk, Server string
	AllowServer  bool
}

type DeliveryAction uint8

const (
	BlockDelivery DeliveryAction = iota
	WaitForPeer
	ProcessEvent
	ReconcileEvent
)

// Decide принимает текущие права и доступность. assigned — сохранённый до
// первой попытки исполнитель. После потери ответа допустима только сверка.
// Отзыв связи с проектом передаётся нулевым маршрутом, а не как сбой сети.
func (r DevelopmentRoute) Decide(assigned string, deskOnline, serverOnline bool) (string, DeliveryAction) {
	if r.Desk == "" || r.Desk == r.Server || (r.AllowServer && r.Server == "") {
		return "", BlockDelivery
	}
	if assigned != "" {
		switch {
		case assigned == r.Desk:
			if deskOnline {
				return assigned, ReconcileEvent
			}
		case r.AllowServer && assigned == r.Server:
			if serverOnline {
				return assigned, ReconcileEvent
			}
		default:
			return "", BlockDelivery
		}
		return assigned, WaitForPeer
	}
	if deskOnline {
		return r.Desk, ProcessEvent
	}
	if r.AllowServer && serverOnline {
		return r.Server, ProcessEvent
	}
	return "", WaitForPeer
}
