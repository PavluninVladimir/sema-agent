// Package desk — агент на рабочем столе: значок в строке меню и
// уведомления Сёмы.
//
// Значок и настоящее уведомление — это Cocoa, а агент написан на Go без
// cgo. Поэтому рисует Меню агента: маленький бандл с LSUIElement
// (нет значка в Dock), который агент берёт готовым из выпуска
// (app.go), держит своим потомком и сам обновляет. Общение — строки JSON
// по трубе (PROTOCOL.md в sema-desk): вниз состояние и уведомления, вверх
// нажатия и ответ «показал».
//
// Приложения не достать — уведомления всё равно показываются, через
// osascript, но значка нет, и об этом сказано в журнале. Молча делать
// вид, что значок есть, нельзя.
package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Card — уведомление Сёмы в том виде, в каком его показывают человеку.
type Card struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Text   string `json:"text"`
	Level  string `json:"level"`
	Screen string `json:"screen"`
	// Sema — из какой Сёмы запись (ключ, "" — главная): ставит агент,
	// чтобы нажатие открыло экран там, откуда она пришла
	Sema string `json:"-"`
}

// Desk — рабочий стол машины: значок, меню и уведомления.
type Desk struct {
	folderRoutes       map[string]string
	desktopFolderKey   string
	desktopFolderRoute func(string) (string, error)
	desktopFolders     []DesktopFolder
	home               string
	// что делать по нажатию: открыть экран Сёмы, перезвонить, выйти
	open      func(screen string)
	reconnect func()

	apps *apps
	// updater — выпуски самого агента; prefs — выбор человека в окне
	// настроек приложения
	updater AgentUpdater
	prefs   prefs
	// logPath — журнал агента (под launchd это agent.log в доме): его
	// строки, разложенные по разделам, показывает окно приложения
	logPath string

	mu      sync.Mutex
	cmd     *exec.Cmd
	pipe    io.Closer // труба к помощнику: закрыть — помощник выходит
	in      *bufio.Writer
	state   state
	address string
	waiting map[int64]chan shown // ждут ответа помощника «показал»
	helper  bool                 // помощник запущен и отвечает
	told    bool                 // про отсутствие помощника уже сказали
	version string               // версия приложения из его «привет»
	// seq — свой номер уведомления для приложения: у каждой Сёмы своя
	// нумерация, и номера двух Сём совпадали бы
	seq     int64
	actions Actions

	permissions     *permissionStore
	permissionOnce  sync.Once
	permissionQueue chan struct{}
}

// appProtocol — номер разговора с приложением, который понимает агент.
const appProtocol = 1

type state struct {
	Kind  string `json:"вид"`
	Link  bool   `json:"связь"`
	Since string `json:"с,omitempty"`
	Err   string `json:"ошибка,omitempty"`
	Wait  int    `json:"ждут"`
	Addr  string `json:"адрес,omitempty"`
	// Agent — версия агента: приложение показывает её в меню и в
	// окне настроек рядом со своей
	Agent string `json:"агент,omitempty"`
	// Sema — версия главной Сёмы: в меню она подписана «Служба», рядом с
	// «UI» (приложение) и «Агент»
	Sema string `json:"сёма_версия,omitempty"`
	// обновления: «Обновлять само» у приложения, новые версии, которые
	// ждут кнопки, экран агента в Сёме (там выбирают, как обновляется
	// агент) и чем кончилась последняя попытка
	AppAuto    bool   `json:"приложение_само"`
	AppNewer   string `json:"приложение_новая,omitempty"`
	AgentNewer string `json:"агент_новая,omitempty"`
	AgentPage  string `json:"агент_экран,omitempty"`
	UpdateErr  string `json:"обновление_ошибка,omitempty"`
	// Updating — что идёт прямо сейчас («Ставлю агента 1.0.10: 3,1 из 12
	// МБ»); пока не пусто, кнопки обновления не запускают второго.
	// UpdateNote — чем кончилось без ошибки («Обновлений нет · 20:45»)
	Updating   string `json:"обновление_идёт,omitempty"`
	UpdateNote string `json:"обновление_итог,omitempty"`
	// несколько Сём: список, назначения папок и ход подключения из окна
	Semas   []SemaView   `json:"сёмы"`
	Folders []FolderView `json:"папки"`
	Adding  *AddView     `json:"подключение,omitempty"`

	MemoryFolderProfiles bool             `json:"memory_folder_profiles,omitempty"`
	MemoryRequests       []MemoryRequest  `json:"memory_requests"`
	PermissionRequests   []permissionView `json:"permission_requests"`
	PermissionGrants     []permissionView `json:"permission_grants"`
}

type shown struct {
	OK  bool
	Why string
}

// New — рабочий стол. Сборка помощника идёт в стороне: пока её нет,
// уведомления показываются запасным путём.
func New(home string, open func(screen string), reconnect func()) *Desk {
	p := loadPrefs(home)
	return &Desk{home: home, open: open, reconnect: reconnect, apps: newApps(home),
		logPath: filepath.Join(home, "agent.log"), prefs: p,
		permissions: newPermissionStore(home), permissionQueue: make(chan struct{}, 1),
		waiting: map[int64]chan shown{}, state: state{Kind: "состояние", AppAuto: p.AppAuto,
			Semas: []SemaView{}, Folders: []FolderView{}, MemoryRequests: []MemoryRequest{}}}
}

// Start — поднять помощника и следить за выпусками приложения. Отдельно
// от New: установка идёт на диск и в сеть, и заводить её должен тот, кто
// действительно живёт на машине, а не всякий, кому понадобился рабочий
// стол.
func (d *Desk) Start() {
	if runtime.GOOS != "darwin" {
		return
	}
	go d.keepHelper()
	go d.watchApp()
}

// AppVersion — версия приложения, назвавшего себя; пусто — его нет.
func (d *Desk) AppVersion() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.version
}

// watchApp — новый выпуск приложения ставится сам, пока человек не снял
// «Обновлять само»: тогда только узнаём о нём, а ставит кнопка. Поставили
// — помощник перезапускается, и keepHelper поднимает уже новый. Раз в
// минуту — не нашла ли проверка агента его новый выпуск (без сети).
func (d *Desk) watchApp() {
	next := time.Now().Add(time.Minute)
	for {
		time.Sleep(time.Minute)
		d.refreshAgentNewer()
		if time.Now().Before(next) {
			continue
		}
		next = time.Now().Add(appCheckEvery)
		d.checkApp(d.appAuto())
	}
}

// restartHelper — закрыть трубу: приложение выходит само, а keepHelper
// поднимает его с диска заново.
func (d *Desk) restartHelper() {
	d.mu.Lock()
	cmd, pipe := d.cmd, d.pipe
	d.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	if d.permissions != nil {
		d.permissions.setOnline(false)
	}
	if pipe != nil {
		_ = pipe.Close()
	}
	// не вышло за пять секунд — останавливаем
	go func() {
		time.Sleep(5 * time.Second)
		d.mu.Lock()
		same := d.cmd == cmd
		d.mu.Unlock()
		if same {
			_ = cmd.Process.Kill()
		}
	}()
}

// Available — умеет ли эта машина показывать уведомления вообще.
// На маке умеет всегда: нет помощника — есть osascript.
func Available() bool { return runtime.GOOS == "darwin" }

// Show — показать уведомление. Возвращает ошибку, если показать не
// удалось: Сёма пометит запись доставленной только по «показал».
func (d *Desk) Show(c Card) error {
	if !Available() {
		return fmt.Errorf("на этой машине показывать нечем (%s)", runtime.GOOS)
	}
	if err := d.showByHelper(c); err == nil {
		return nil
	} else {
		log.Printf("значок: помощник не показал (%v), показываю системой", err)
	}
	return showByScript(c)
}

// showByHelper — показать через помощника и дождаться его ответа.
func (d *Desk) showByHelper(c Card) error {
	d.mu.Lock()
	if !d.helper || d.in == nil {
		d.mu.Unlock()
		return fmt.Errorf("помощник не запущен")
	}
	ch := make(chan shown, 1)
	d.seq++
	id := d.seq
	d.waiting[id] = ch
	err := d.write(map[string]any{"вид": "уведомление", "id": id, "заголовок": c.Title,
		"текст": c.Text, "уровень": c.Level, "экран": c.Screen, "сёма": c.Sema, "запись": c.ID})
	d.mu.Unlock()
	if err != nil {
		d.forget(id)
		return err
	}
	select {
	case res := <-ch:
		if !res.OK {
			return fmt.Errorf("%s", res.Why)
		}
		return nil
	case <-time.After(10 * time.Second):
		d.forget(id)
		return fmt.Errorf("помощник молчит")
	}
}

func (d *Desk) forget(id int64) {
	d.mu.Lock()
	delete(d.waiting, id)
	d.mu.Unlock()
}

// showByScript — запасной путь: системное уведомление без кнопок. Хуже
// помощника, но человек хотя бы видит, что его ждут.
func showByScript(c Card) error {
	if os.Getenv("SEMA_DESK_QUIET") != "" {
		// в проверках на живой машине всплывающие окна ни к чему
		return fmt.Errorf("тихий режим: показывать нечем")
	}
	esc := func(s string) string {
		s = strings.ReplaceAll(s, "\\", "\\\\")
		return strings.ReplaceAll(s, `"`, `\"`)
	}
	script := fmt.Sprintf(`display notification "%s" with title "Сёма" subtitle "%s"`,
		esc(clip(c.Text, 200)), esc(clip(c.Title, 100)))
	return exec.Command("/usr/bin/osascript", "-e", script).Run()
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Link — состояние провода к Сёме: значок и меню говорят одно и то же.
func (d *Desk) Link(up bool, since time.Time, why string) { d.SemaLink("", up, since, why) }

// Count — сколько записей ждёт человека: точка у значка и число в меню.
func (d *Desk) Count(n int) { d.SemaCount("", n) }

// Address — адрес Сёмы в браузере: по нему открываются экраны.
func (d *Desk) Address(addr string) { d.SemaAddress("", addr) }

// sendJournal — ответ окну журнала: записи после смещения и новое
// смещение. Читается файл в стороне от трубы: большой журнал не должен
// задерживать уведомления.
func (d *Desk) sendJournal(after int64, limit int) {
	entries, end, fresh, err := ReadJournal(d.logPath, after, limit)
	reply := map[string]any{"вид": "журнал", "записи": entries, "конец": end, "сначала": fresh}
	if entries == nil {
		reply["записи"] = []Entry{}
	}
	if err != nil {
		reply["ошибка"] = err.Error()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.helper || d.in == nil {
		return
	}
	_ = d.write(reply)
}

// AgentVersion — версия агента для меню и окна настроек.
func (d *Desk) AgentVersion(v string) {
	d.mu.Lock()
	d.state.Agent = v
	d.mu.Unlock()
	d.push()
}

// Addr — известный адрес Сёмы.
func (d *Desk) Addr() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.address
}

func (d *Desk) push() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.helper || d.in == nil {
		return
	}
	_ = d.write(d.state)
}

// write — строка помощнику. Зовётся под замком.
func (d *Desk) write(v any) error {
	if snapshot, ok := v.(state); ok && d.permissions != nil {
		snapshot.PermissionRequests, snapshot.PermissionGrants = d.permissions.views()
		v = snapshot
	}
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := d.in.Write(append(body, '\n')); err != nil {
		return err
	}
	return d.in.Flush()
}

// keepHelper — помощник должен жить: упал — поднимаем с растущей паузой,
// как провод. Уведомления при этом не теряются: непоказанное уходит
// запасным путём, а Сёма узнаёт правду в ответе.
func (d *Desk) keepHelper() {
	wait := time.Second
	for {
		started := time.Now()
		if err := d.runHelper(); err != nil {
			d.sayOnce(err)
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		time.Sleep(wait)
		if wait < time.Minute {
			wait *= 2
		}
	}
}

// sayOnce — про отсутствие помощника говорим один раз: журнал не должен
// заполняться одной и той же строкой каждую минуту.
func (d *Desk) sayOnce(err error) {
	d.mu.Lock()
	first := !d.told
	d.told = true
	d.mu.Unlock()
	if first {
		log.Printf("приложение: %v — уведомления показываю системой, значка не будет", err)
	}
}

func (d *Desk) runHelper() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	path, err := d.apps.Binary(ctx)
	cancel()
	if err != nil {
		return err
	}
	cmd := exec.Command(path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = &appLog{}
	if err := cmd.Start(); err != nil {
		return err
	}
	d.mu.Lock()
	d.cmd, d.pipe, d.in, d.helper, d.told = cmd, stdin, bufio.NewWriter(stdin), true, false
	st := d.state
	d.mu.Unlock()
	log.Printf("приложение запущено (%s)", path)
	d.mu.Lock()
	_ = d.write(st)
	d.mu.Unlock()

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		d.fromHelper(sc.Bytes())
	}
	if d.permissions != nil {
		d.permissions.setOnline(false)
	}
	err = cmd.Wait()
	d.mu.Lock()
	d.helper, d.in, d.cmd, d.pipe, d.version = false, nil, nil, nil, ""
	for id, ch := range d.waiting {
		ch <- shown{OK: false, Why: "помощник закрылся"}
		delete(d.waiting, id)
	}
	d.mu.Unlock()
	if err != nil {
		return fmt.Errorf("помощник вышел: %w", err)
	}
	return fmt.Errorf("помощник закрылся")
}

// fromHelper — что помощник говорит наверх: показал или нет, нажали на
// уведомление, выбрали пункт меню.
func (d *Desk) fromHelper(line []byte) {
	if d.fromMemoryRequestHelper(line) || d.fromPermissionHelper(line) {
		return
	}
	var msg struct {
		Kind        string `json:"вид"`
		ID          int64  `json:"id"`
		OK          bool   `json:"ок"`
		Why         string `json:"почему"`
		Screen      string `json:"экран"`
		What        string `json:"что"`
		Ver         string `json:"версия"`
		Proto       int    `json:"протокол"`
		Permissions bool   `json:"permissions"`
		After       *int64 `json:"после"`
		Limit       int    `json:"сколько"`
		// AppAuto — «Обновлять само» из окна настроек
		AppAuto *bool `json:"приложение_само"`
		// несколько Сём: чья запись или пункт, подключение и папки
		Sema          *string   `json:"сёма"`
		Key           string    `json:"ключ"`
		Addr          string    `json:"адрес"`
		Code          string    `json:"код"`
		LinkAddr      string    `json:"провод"`
		Path          string    `json:"путь"`
		Profiles      *[]string `json:"профили"`
		HistoryImport *bool     `json:"импорт_истории"`
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}
	sema := ""
	if msg.Sema != nil {
		sema = *msg.Sema
	}
	switch msg.Kind {
	case "журнал?":
		after := int64(-1)
		if msg.After != nil {
			after = *msg.After
		}
		go d.sendJournal(after, msg.Limit)
	case "привет":
		d.mu.Lock()
		d.version = msg.Ver
		d.mu.Unlock()
		if d.permissions != nil {
			d.permissions.setOnline(msg.Permissions && msg.Proto == appProtocol)
			d.pushPermissions()
		}
		log.Printf("приложение %s на связи (протокол %d)", msg.Ver, msg.Proto)
		if msg.Proto > appProtocol {
			log.Printf("приложение говорит протоколом %d, агент знает %d — новое он пропустит; обновите агента",
				msg.Proto, appProtocol)
		}
	case "показал":
		d.mu.Lock()
		ch := d.waiting[msg.ID]
		delete(d.waiting, msg.ID)
		d.mu.Unlock()
		if ch != nil {
			ch <- shown{OK: msg.OK, Why: msg.Why}
		}
	case "нажали":
		d.mu.Lock()
		open := d.actions.Open
		d.mu.Unlock()
		if open != nil {
			open(sema, msg.Screen)
		} else if d.open != nil {
			d.open(msg.Screen)
		}
	case "добавить сёму":
		go d.addSema(msg.Addr, msg.Code, msg.LinkAddr)
	case "убрать сёму":
		go d.removeSema(msg.Key)
	case "папка":
		if msg.Sema != nil && msg.Profiles == nil && msg.HistoryImport == nil {
			go d.setFolder(msg.Path, sema)
		}
	case "профили папки":
		if msg.Profiles != nil && msg.Sema == nil {
			go d.setFolderProfiles(msg.Path, *msg.Profiles, msg.HistoryImport)
		}
	case "настройка":
		if msg.AppAuto != nil {
			d.setAppAuto(*msg.AppAuto)
		}
	case "пункт":
		switch msg.What {
		case "переподключиться":
			d.mu.Lock()
			again := d.actions.Reconnect
			d.mu.Unlock()
			if again != nil {
				again(sema)
			} else if d.reconnect != nil {
				d.reconnect()
			}
		case "журнал":
			d.open("$журнал")
		case "обновить приложение":
			go d.updateApp()
		case "обновить агента":
			go d.updateAgent()
		case "проверить обновления":
			go d.checkAll()
		}
	}
}

// appLog — поток ошибок приложения построчно в журнал агента: со временем
// и подписью «приложение:». Раньше поток шёл в файл как есть, и окно
// журнала показывало такие строки без времени, в «Прочем».
type appLog struct {
	mu  sync.Mutex
	buf []byte
}

func (a *appLog) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.buf = append(a.buf, p...)
	for {
		i := bytes.IndexByte(a.buf, '\n')
		if i < 0 {
			break
		}
		a.line(string(a.buf[:i]))
		a.buf = a.buf[i+1:]
	}
	if len(a.buf) > 64<<10 { // строка без конца — не копим бесконечно
		a.line(string(a.buf))
		a.buf = nil
	}
	return len(p), nil
}

func (a *appLog) line(s string) {
	if s = strings.TrimSpace(s); s != "" {
		log.Printf("приложение: %s", appText(s))
	}
}
