// Сёма-агент. У экземпляра одна роль — Устройство или Шлюз
// (role.go), они не совмещаются: агент читает репозитории человека,
// шлюз смотрит в интернет, и в одном теле это разные полномочия.
//
// Агент: карточки кода (пул языковых серверов вместо содержимого
// файлов), память Сёмы и уведомления. Claude Code и Codex говорят с ним по
// stdio и по местной двери (сокет), Сёма — по своему постоянному проводу
// (internal/link), не по HTTP: тот остался только для одноразового входа по
// приглашению. Агент только читает: файлов не правит, команд не запускает.
//
// Шлюз (internal/gate): лицо Сёмы в интернете. Держит домен, принимает
// запросы браузеров и вносит их к нему тем же проводом. Направление TCP
// здесь обратное — **звонит Сёма**, потому что прячется он, а у шлюза
// адрес постоянный; роли шифрованного разговора при этом прежние. Поэтому у
// шлюза нет `-link`: набирать некуда, он слушает.
//
// Запуск:
//
//	semaagent                                   # для агента разработки: сам найдёт демона
//	semaagent -enroll <код> -role агент         # разово: получить удостоверение
//	semaagent -link sema.local:8766              # агент-демон: провод к Сёме и местная дверь
//	semaagent -daemon                            # то же, адреса Сём — из их sema.json
//	semaagent -enroll <код> -sema <адрес> -add   # подключить ещё одну Сёму
//	semaagent -gate-sema 0.0.0.0:8767 \          # шлюз: ждёт звонка Сёмы на один порт
//	          -gate-http 127.0.0.1:8770 \        #   и принимает браузеры из петли, за nginx
//	          -gate-domain sema.example.org
//
// Ставится и обновляется одинаково на Linux и на Mac — порядок и файлы
// службы (systemd, launchd) лежат в deploy/, см. deploy/README.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
	"github.com/PavluninVladimir/sema-agent/internal/gate"
	semalink "github.com/PavluninVladimir/sema-agent/internal/link"
	"github.com/PavluninVladimir/sema-agent/internal/lsp"
	"github.com/PavluninVladimir/sema-agent/internal/semas"
	"github.com/PavluninVladimir/sema-agent/internal/update"
)

// candidateCapabilities — что машина вообще умеет, без учёта роли.
// Показывать уведомления умеет не всякая машина, поэтому способность
// объявляется только там, где ей есть чем заняться. Роль сужает этот
// список дальше (capabilitiesFor) — объявляет агент, разрешает человек, а
// роль решает раньше обоих.
// Развилка вынесена в отдельную функцию нарочно: на маке desk.Available()
// всегда true, и тест, спрашивающий у машины, на маке проверял бы одну
// половину правила, а вторую — только на Linux. Так проверяются обе
// стороны где угодно.
func candidateCapabilities() []string { return machineCapabilities(desk.Available()) }

func machineCapabilities(hasDesktop bool) []string {
	// шлюзовая есть на любой машине: ей не нужен ни рабочий стол, ни
	// языковые серверы. Роли она всё равно не перепадёт — capabilitiesFor
	// отсеет её у агента с названной причиной
	can := []string{"код", "память", "обмен", canExecutor, CanGateway}
	if hasDesktop {
		can = append(can, "уведомления")
	}
	return can
}

// reportDesktop — Меню агента и osascript
// есть только на маке: это Cocoa. На Linux их нет, и агент говорит об этом
// вслух один раз при старте, а не падает и не молчит — обещать Сёме
// доставку, которой не будет, хуже, чем её не обещать. Тегов сборки для
// этого не нужно: код собирается под обе системы, хватает проверки во
// время работы (design.md, решение 2).
func reportDesktop() {
	if desk.Available() {
		return
	}
	log.Printf("рабочего стола на %s нет: ни значка в строке меню, ни системных уведомлений — "+
		"способность «уведомления» Сёме не объявляю", runtime.GOOS)
}

// capabilitiesFor — candidateCapabilities, отфильтрованные ролью.
// Отказанное не пропадает молча: причина идёт в журнал, а не только в
// код (spec: «попытка объявить способности чужой роли — событие с
// причиной, а не тихий пропуск»).
func capabilitiesFor(role Role) []string {
	allowed, denied := allowedForRole(role, candidateCapabilities())
	for name, why := range denied {
		log.Printf("способность %q не объявлена Сёме: %s", name, why)
	}
	return allowed
}

// Version — версия агента: печатается Сёме при знакомстве. Обновление не
// должно быть невидимым (design.md, риск «Обновление меняет поведение
// молча»). Настоящее значение подставляет линковщик при сборке
// (-ldflags "-X main.Version=…", см. Makefile); без него — «dev».
var Version = "dev"

// defaultHome — где лежит удостоверение агента.
func defaultHome() string {
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".sema-agent")
	}
	return ".sema-agent"
}

// agentFlags — все флаги в одном наборе. Отдельной функцией, а не прямо в
// main: файлы службы в deploy/ передают флаги строкой, и перед ними эта
// функция — единственный справочник правды. Тест сверяет одно с другим:
// переименованный флаг иначе сломал бы службу молча, и узналось бы это
// только после перезагрузки машины.
type agentFlags struct {
	enroll, role, sema, link, home, hook, who *string
	// daemon — быть демоном без -link: адреса Сём в их sema.json;
	// add — -enroll подключает ещё одну Сёму, а не заменяет главную
	daemon, add         *bool
	maxServers, idleMin *int
	knowledgeMs         *int
	// шлюз: два адреса, и путать их нельзя. gateSema — публичный порт,
	// куда звонит Сёма (единственное, что открывают на домашнем роутере);
	// gateHTTP — петля, откуда берёт запросы край (nginx).
	gateSema, gateHTTP, gateDomain *string
	gateACME                       *bool
	// обновление: номер, способ установки на этой машине, как часто
	// проверять выпуски и режим установщика (agent-self-update)
	version, updateApply                             *bool
	updateVia, updateRepo, updateWant, updateRestart *string
	updateCheck                                      *time.Duration
}

func newFlags(fs *flag.FlagSet) *agentFlags {
	return &agentFlags{
		enroll: fs.String("enroll", "", "одноразовый код приглашения от Сёмы: получить удостоверение и выйти"),
		role:   fs.String("role", "устройство", "роль Сёма Агента при входе по приглашению: устройство или шлюз"),
		sema:   fs.String("sema", "http://127.0.0.1:8765", "адрес Сёмы для входа по приглашению"),
		link:   fs.String("link", "", "адрес провода главной Сёмы, например 127.0.0.1:8766; пусто — из её sema.json"),
		daemon: fs.Bool("daemon", false, "быть демоном: провода ко всем подключённым Сёмам и местная дверь. "+
			"Без единой Сёмы демон живёт и ждёт подключения"),
		add:         fs.Bool("add", false, "с -enroll: подключить ещё одну Сёму (первая подключённая становится главной)"),
		home:        fs.String("home", defaultHome(), "где хранить удостоверение агента"),
		hook:        fs.String("hook", "", "вид события хука: session-start, note, session-end, subagent-note, executor-stop"),
		who:         fs.String("agent", "Claude Code", "клиент памяти, например Pi, Claude Code, Qwen Code, Codex"),
		maxServers:  fs.Int("max", 3, "сколько языковых серверов держать одновременно"),
		idleMin:     fs.Int("idle", 20, "через сколько минут тишины гасить языковой сервер"),
		knowledgeMs: fs.Int("knowledge-ms", 800, "сколько миллисекунд карточка ждёт приложение из памяти Сёмы; истёк срок — карточка уходит с пометкой"),
		gateSema: fs.String("gate-sema", "", "шлюз: публичный адрес, куда звонит Сёма, например 0.0.0.0:8767. "+
			"Один порт на всё — и провод, и потоки браузера"),
		gateHTTP: fs.String("gate-http", gate.Defaults().BrowserAddr,
			"шлюз: где принимать браузеры; по умолчанию петля, край держит nginx"),
		gateDomain: fs.String("gate-domain", "", "шлюз: имя, под которым Сёма видна снаружи"),
		gateACME: fs.Bool("gate-acme", false, "шлюз: получать публичный сертификат самому (запасной путь; "+
			"нужны свободные 80 и 443 — там, где край держит nginx, включать не надо)"),
		version: fs.Bool("version", false, "напечатать номер версии и выйти"),
		updateVia: fs.String("update-via", "", "как ставится обновление на этой машине: request (системная служба, "+
			"бинарник меняет установщик от root), launchd:<метка> или systemd-user:<служба>; пусто — не ставить"),
		updateCheck: fs.Duration("update-check", 6*time.Hour, "как часто проверять выпуски; 0 — только по вопросу Сёмы"),
		updateRepo:  fs.String("update-repo", update.DefaultRepo, "репозиторий GitHub с выпусками агента"),
		updateApply: fs.Bool("update-apply", false, "установщик: поставить выпуск, перезапустить службу и выйти"),
		updateWant:  fs.String("update-want", "", "установщик: какой номер ставить; пусто — из просьбы <дом>/update/request"),
		updateRestart: fs.String("update-restart", "", "установщик: как перезапустить службу — systemd:<служба>, "+
			"systemd-user:<служба> или launchd:<метка>"),
	}
}

func main() {
	fs := flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	codeStats := fs.Bool("code-stats", false, "счётчик чтений кода выбранного проекта")
	codeGraph := fs.Bool("code-map", false, "карта исходников выбранного проекта")
	codeFile := fs.String("code-file", "", "выбранный файл проекта")
	codeEdit := fs.String("code-edit", "", "открыть исходник с разрешением на запись")
	codeSave := fs.String("code-save", "", "записать исходник после сверки, версии читаются из JSON на stdin")
	codeProject := fs.String("code-project", "", "локальная рабочая папка для панели кода")
	codeChoice := fs.String("code-profile", "", "профиль памяти кода или inherit")
	defaultMemory := fs.String("default-code-memory", "", "code1: профиль Сёмы на Mac по умолчанию для Codex и Pi, list или off")
	memoryFolder := fs.String("code-memory-folder", "", "явно назначить рабочей папке локальный профиль памяти по умолчанию")
	codeExpected := fs.String("code-expected", "", "предыдущее назначение папки")
	codeHistory := fs.String("code-history", "", "импорт истории при назначении: import или off")
	dev := fs.Bool("development", false, "локальное управление командой разработки")
	f := newFlags(fs)
	listRoutes := fs.Bool("development-list", false, "показать отпечатки подключённых Сём и выйти")
	bind := fs.String("development-project", "", "назначить проекту пару Сёмы на Mac и сервера")
	deskRoot := fs.String("development-desk", "", "отпечаток Сёмы на Mac")
	serverRoot := fs.String("development-server", "", "отпечаток удалённого Сёмы")
	zamysel := fs.Bool("zamysel", false, "локальные планы и поручения Замысла (JSON из stdin)")
	openSpec := fs.Bool("openspec", false, "локальная очередь OpenSpec (JSON из stdin)")
	desktopFolders := fs.Bool("desktop-folders", false, "обновить список папок Сёмы на Mac (JSON из stdin)")
	pairSpace := fs.Bool("pair-space", false, "подключить пространство Сёмы на Mac через локальный сокет (JSON из stdin)")
	_ = fs.Parse(os.Args[1:])
	var editFlag, saveFlag, unrelatedFlag bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "code-edit":
			editFlag = true
		case "code-save":
			saveFlag = true
		case "code-project", "home":
		default:
			unrelatedFlag = true
		}
	})
	if editFlag || saveFlag {
		if *codeProject == "" || editFlag == saveFlag || unrelatedFlag || fs.NArg() != 0 {
			log.Fatal("укажите -code-project и одно из -code-edit или -code-save")
		}
		file := *codeEdit
		if saveFlag {
			file = *codeSave
		}
		if err := codeEditCLI(*f.home, *codeProject, file, saveFlag, os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *defaultMemory != "" {
		if *defaultMemory == "list" {
			for _, station := range semas.List(*f.home) {
				if defaultMemoryTarget(station) {
					fmt.Printf("%s\t%s\n", profileID(station), station.Name())
				}
			}
		} else if err := setDefaultMemory(*f.home, *defaultMemory); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *memoryFolder != "" {
		root, err := assignDefaultMemoryFolder(*f.home, *memoryFolder)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(root)
		return
	}
	if *openSpec || *zamysel {
		id, found := semalink.Load(*f.home)
		if roleFromIdentity(id.Role, found) != RoleResident {
			_ = json.NewEncoder(os.Stdout).Encode(openSpecResponse{Error: "очередь OpenSpec доступна только локальному агенту"})
			return
		}
		if err := openSpecCLI(*f.home, os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *desktopFolders {
		if err := publishDesktopFolders(*f.home, os.Stdin); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *pairSpace {
		if err := pairDesktop(*f.home, os.Stdin); err != nil {
			log.Fatal(err)
		}
		return
	}
	codeHome = *f.home
	if *codeStats {
		if *codeProject == "" || *codeGraph || *codeFile != "" || *codeChoice != "" {
			log.Fatal("для -code-stats укажите только -code-project")
		}
		result, err := readCodeStats(*f.home, *codeProject)
		if err != nil {
			log.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			log.Fatal(err)
		}
		return
	}
	var importHistory *bool
	if *codeHistory != "" {
		if *codeProject == "" || *codeChoice == "" || (*codeHistory != "import" && *codeHistory != "off") {
			log.Fatal("укажите -code-history=import или off вместе с назначением подключения и папки")
		}
		enabled := *codeHistory == "import"
		importHistory = &enabled
	}
	if *codeProject != "" {
		wantsCode := *codeGraph || *codeFile != ""
		if wantsCode && *codeChoice != "" {
			log.Fatal("назначение профиля и чтение кода выполняются отдельными командами")
		}
		p, err := repoProfileFor(*f.home, *codeProject)
		if err == nil && *codeChoice != "" {
			choice := *codeChoice
			if choice == "inherit" {
				choice = ""
			}
			if importHistory == nil {
				p, err = setRepoProfile(*f.home, p.Root, *codeExpected, choice)
			} else {
				p, err = setRepoProfileHistory(*f.home, p.Root, *codeExpected, choice, importHistory)
			}
		}
		if err != nil {
			log.Fatal(err)
		}
		var result any = p
		if wantsCode {
			result, err = readCodeProject(*f.home, p, *codeFile)
			if err != nil {
				log.Fatal(err)
			}
		}
		if err = json.NewEncoder(os.Stdout).Encode(result); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *listRoutes || *bind != "" || *deskRoot != "" || *serverRoot != "" {
		if err := configureDevelopment(*f.home, *f.link, *listRoutes, *bind, *deskRoot, *serverRoot); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *dev {
		studio := newStudio(*f.home, nil)
		studio.menuSocket = socketPath(*f.home)
		log.Fatal(studio.serve())
	}
	enroll, roleFlag, sema, link := f.enroll, f.role, f.sema, f.link
	home, hook, who := f.home, f.hook, f.who
	maxServers, idleMin := f.maxServers, f.idleMin

	log.SetOutput(os.Stderr) // stdout занят разговором по stdio

	if *f.version {
		fmt.Println(Version)
		return
	}
	if *f.updateApply {
		os.Exit(runInstaller(f))
	}

	// хук памяти: событие приходит на стандартный вход, ответ уходит на
	// стандартный выход. Код возврата всегда нулевой — сессия агента
	// разработки не должна падать из-за памяти
	if *hook != "" {
		client := *who
		if *hook == "memory-gate" {
			_ = json.NewEncoder(os.Stdout).Encode(memoryGate(client, *home, os.Stdin))
			return
		}
		if *hook == "executor-stop" {
			if reason := executorStop(*home, client, os.Stdin); reason != "" {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"decision": "block", "reason": reason})
			} else {
				fmt.Println("{}")
			}
			return
		}
		printHook(*hook, client, runHook(*hook, client, *home, os.Stdin))
		return
	}

	// вход по приглашению: получаем удостоверение и выходим — дальше
	// агент запускается уже с ним. Роль запрошена флагом, но главное
	// слово за Сёмой: код выдавала она, и если человек выбрал роль там,
	// её ответ это подтвердит или поправит (Enroll разбирает оба случая).
	if *enroll != "" {
		role, ok := ParseRole(*roleFlag)
		if !ok {
			log.Fatalf("роль %q не распознана: устройство или шлюз", *roleFlag)
		}
		if *f.add {
			s, err := semas.Add(*home, semas.AddInput{Addr: *sema, Code: *enroll, Link: *link,
				Role: string(role), Can: capabilitiesFor(role)}, semalink.Enroll)
			if err != nil {
				log.Fatalf("подключение Сёмы: %v", err)
			}
			log.Printf("Сёма %s подключена: агент «%s», провод %s; демон поднимет его в течение полуминуты",
				s.Name(), s.ID.Name, s.Link)
			return
		}
		id, err := semalink.Enroll(*sema, *enroll, string(role), capabilitiesFor(role))
		if err != nil {
			log.Fatalf("вход по приглашению: %v", err)
		}
		if err := semalink.Save(*home, id); err != nil {
			log.Fatalf("удостоверение не сохранилось: %v", err)
		}
		// адрес Сёмы рядом с удостоверением: демону с -daemon флаг -link
		// не нужен, а окно открывает экраны там
		if addr, err := semas.NormalizeAddr(*sema); err == nil {
			linkAddr := *link
			if linkAddr == "" {
				linkAddr = semas.LinkFor(addr)
			}
			if err := semas.SaveConf(*home, semas.Conf{Addr: addr, Link: linkAddr}); err != nil {
				log.Printf("адрес Сёмы не сохранился: %v", err)
			}
		}
		if id.Role != string(role) {
			// человек выбрал роль там, где выдавал код, — и его слово
			// главнее нашего флага. Молча подменять роль нельзя: с ней
			// меняется всё, что агент вообще станет объявлять
			log.Printf("Сёма закрепил роль «%s», а просили «%s»: способности буду объявлять по его роли", Role(id.Role).label(), role.label())
		}
		log.Printf("удостоверение получено: агент «%s», роль «%s», хранится в %s", id.Name, Role(id.Role).label(), *home)
		return
	}

	// демон живёт сокетом в домашней папке: его слышат и обёртки, и хуки.
	// Роль процесса решает не флаг, а дверь: кто её открыл — тот демон,
	// остальные к нему приходят
	sock := socketPath(*home)
	// демон — тот, кто держит провод к Сёме: он же открывает местную
	// дверь остальным. У шлюза провод тот же, но звонит по нему Сёма,
	// поэтому флага -link у него нет вовсе — демоном его делает -gate-sema
	daemon := *link != "" || *f.gateSema != "" || *f.daemon
	var door net.Listener
	if daemon {
		l, err := listenLocal(sock)
		if err != nil {
			log.Fatalf("местная дверь %s занята: демон уже запущен (%v)", sock, err)
		}
		door = l
		defer door.Close()
		// отметка для установщика: по ней он понимает, что новая версия
		// поднялась, а без неё через минуту вернул бы прежнюю
		if err := update.MarkRunning(*home, Version); err != nil {
			log.Printf("обновление: отметка запуска не записалась: %v", err)
		}
	} else if localAlive(sock) {
		// демон уже запущен — работаем тонкой обёрткой: языковой сервер
		// поднимается один раз на всех клиентов, а не по разу на каждого
		proxyLocal(sock)
		return
	}

	id, hasIdentity := semalink.Load(*home)
	role := roleFromIdentity(id.Role, hasIdentity)
	reportDesktop()
	caps := capabilitiesFor(role)

	var pool *lsp.Pool
	if hasCap(caps, "код") {
		pool = lsp.NewPool(lsp.DefaultRegistry(), *maxServers, time.Duration(*idleMin)*time.Minute)
		defer pool.Close()
	}

	srv := &server{}
	srv.pool = pool
	srv.loadSavings(savingsPath(*home))
	srv.codeStatsFile = codeStatsPath(*home)
	srv.knowledgeWait = time.Duration(*f.knowledgeMs) * time.Millisecond
	if pool != nil {
		srv.tools = tools(pool, srv)

	}

	// демон живёт сетью: разговор по stdio ведём заодно, но выход из него
	// (а он случается сразу, если агента запустили в фоне) не должен
	// ронять демона
	// постоянная связь с Сёмой: звоним сами и держим соединение. Сём
	// бывает несколько (fleet.go): у каждой свой провод
	var toSema memoryCaller
	var conn *semalink.Conn
	// шлюз держит тот же провод, но соединение по нему открывает Сёма:
	// прячется он, а звонит тот, кого не найти по адресу
	asGateway := hasCap(caps, CanGateway) && *f.gateSema != ""
	if *f.gateSema != "" && !hasCap(caps, CanGateway) {
		log.Fatalf("Обслуживать входящие запросы может только Шлюз: роль «%s». "+
			"Шлюза заводят своим приглашением — роль выбирается там, где Сёма выдаёт код", role.label())
	}
	// обновление не способность: методы есть у любой роли, а что
	// ставить, решает агент — последний выпуск со сверкой суммы
	var checker *update.Checker
	var permissionDesk *desk.Desk
	if daemon {
		checker = newChecker(f, *home)
		go checker.Loop(context.Background())
	}
	switch {
	case asGateway:
		if !hasIdentity {
			log.Fatalf("нет удостоверения в %s: получите его по приглашению (-enroll <код>)", *home)
		}
		conn = semalink.New(id, *link, caps, string(role), Version, map[string]semalink.Handler{})
		for name, h := range updateHandlers(checker) {
			conn.Handle(name, h)
		}
		toSema = conn
		srv.sema = conn
	case daemon:
		fl := newFleet(*home, *link)
		fl.can, _ = allowedForRole(RoleResident, candidateCapabilities())
		// рабочий стол: значок в строке меню, уведомления Сём и окно
		// приложения — только у роли, которой это положено
		var n *notifier
		if hasCap(caps, "уведомления") {
			n = newNotifier(*home)
			permissionDesk = n.desk
			n.fleet = fl
			srv.memoryAreaNotice = func(key, path, text string) {
				_ = n.desk.Show(desk.Card{Title: "Память Сёмы · " + filepath.Base(path), Text: text, Level: "warn", Screen: "memory~areas", Sema: key})
			}
		}
		fl.managed = runManaged
		fl.build = func(s semas.Sema) *semalink.Conn {
			r := roleFromIdentity(s.ID.Role, true)
			sc, _ := allowedForRole(r, candidateCapabilities())
			// обработчики способности «код» идут по проводу, только когда
			// роль её вообще допускает — иначе Сёма получил бы список
			// методов, которых у этой роли по спеке нет
			handlers := map[string]semalink.Handler{}
			if hasCap(sc, "код") && pool != nil {
				handlers = agentHandlers(srv, "Сервер Сёмы · "+profileID(s))
			}
			if r == RoleResident && hasCap(sc, canExecutor) && len(managedProfiles(s)) > 0 {
				sc, _ = allowedForRole(r, append(sc, canManaged))
			}
			c := semalink.New(s.ID, s.Link, sc, string(r), Version, handlers)
			c.Name = s.Key
			if hasCap(sc, "обмен") {
				fl.enableFederation(c, s.ID.Root)
				fl.enableCodeMemoryFolders(c, s)
				if permissionDesk != nil && desktopSource(s) {
					fl.enableSpacePairing(c, s, permissionDesk.RequestPermission)
				}
			}
			for name, h := range updateHandlers(checker) {
				c.Handle(name, h)
			}
			if n != nil && hasCap(sc, "уведомления") {
				for name, h := range n.handlersFor(s) {
					c.Handle(name, h)
				}
				c.OnState = n.stateFor(s.Key, c)
			}
			return c
		}
		if n != nil {
			fl.onChange = n.semasChanged
			actions := desk.Actions{Open: n.openAt, Reconnect: n.reconnectAt,
				Add: fl.add, Remove: fl.remove, Folder: fl.setFolder, FolderHistory: fl.setFolderHistory}
			fl.onFolders = n.desk.SetFolders
			if desk.Available() {
				fl.memoryRequests = newMemoryRequests(fl, n.desk)
				actions.MemoryRequestDecision = fl.memoryRequests.decide
				fl.onFolders = func(folders map[string]string) {
					fl.memoryRequests.refresh()
					n.desk.SetFolders(folders)
				}
			}
			n.desk.SetActions(actions)
			n.desk.SetFolders(semas.LoadFolders(*home))
			// окно приложения показывает новый выпуск агента и ставит его
			// по кнопке; как агент обновляется сам, выбирают в Сёме
			page := "settings:agents"
			if id.Name != "" {
				page += "@" + id.Name
			}
			n.desk.SetAgentUpdater(checker, page)
		}
		fl.Sync()
		go fl.Loop(context.Background())
		if n != nil {
			n.Start()
		}
		toSema = fl
		srv.sema = fl
	}
	// инструменты памяти появляются последними: обработчики способности
	// «код» собраны выше, и память в них попасть не должна — иначе Сёма
	// спрашивала бы саму себя через агента. Реестр дописываем до того,
	// как провод и двери начнут его читать
	if hasCap(caps, canExecutor) {
		srv.tools = append(srv.tools, localCatalog(), openSpecTool(), zamyselTool(), projectPasswordTool())
	}
	if hasCap(caps, canExecutor) && toSema != nil {
		srv.tools = append(srv.tools, executorTool(toSema))
	}
	if hasCap(caps, "память") {
		srv.tools = append(srv.tools, memoryTools(toSema)...)
	}
	if pool != nil {
		srv.dev = newStudio(*home, toSema)
		srv.dev.desk = permissionDesk
		srv.tools = append(srv.tools, srv.dev.contextTool())
		srv.tools = append(srv.tools, srv.dev.readTools()...)
		srv.tools = append(srv.tools, srv.dev.decisionTools()...)
		srv.dev.guard(srv.tools)
	}
	// Звонит либо агент, либо Сёма — но не оба. Агент набирает сам
	// (ноутбук спит, меняет сеть, стоит за роутером), а к шлюзу звонит
	// Сёма: адрес постоянный у шлюза, а прячется Сёма.
	if asGateway {
		startGateway(context.Background(), f, conn, *home)
	}

	if door != nil {
		logLocal(sock)
		go srv.serveLocal(door)
	}

	if daemon {
		// демон без сетевого рта живёт сокетом; стандартный вход под
		// launchd это /dev/null, и выход из разговора по stdio не повод
		// гасить дверь
		go srv.serveStdio(os.Stdin, os.Stdout)
		select {}
	}
	srv.serveStdio(os.Stdin, os.Stdout)
}

// repoRoot — корень проекта для файла: языковой сервер работает с
// проектом целиком, а не с папкой. Ищем вверх по приметам сборки, потом
// git; папка файла — последнее средство.
var rootMarks = []string{"go.mod", "Cargo.toml", "package.json", "Package.swift", "pyproject.toml", ".git"}

// findFile — путь к файлу репозитория по корню работы и пути из записи
// памяти. Координата хранится по-разному: у старых записей это путь от
// корня репозитория («internal/engine/rag.go»), у новых — от корня
// зонтика («server/internal/web/icons.go»). Пробуем оба, а гадать по
// всей машине не пытаемся: не нашли — так и говорим.
func findFile(roots []string, file string) (string, bool) {
	file = strings.TrimPrefix(strings.TrimSpace(file), "/")
	if file == "" {
		return "", false
	}
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		candidates := []string{filepath.Join(root, file)}
		for _, sub := range []string{"server", "app", "agent"} {
			candidates = append(candidates, filepath.Join(root, sub, file))
		}
		for _, cand := range candidates {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand, true
			}
		}
	}
	return "", false
}

// findDir — папка по рабочим корням, как findFile для файла.
func findDir(roots []string, dir string) (string, bool) {
	dir = strings.Trim(strings.TrimSpace(dir), "/")
	if dir == "" {
		return "", false
	}
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		candidates := []string{filepath.Join(root, dir)}
		for _, sub := range []string{"server", "app", "agent", "server/internal"} {
			candidates = append(candidates, filepath.Join(root, sub, dir))
		}
		for _, cand := range candidates {
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				return cand, true
			}
		}
	}
	return "", false
}

func repoRoot(path string) string {
	dir := path
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		dir = filepath.Dir(path)
	}
	for cur := dir; cur != "/" && cur != "."; cur = filepath.Dir(cur) {
		for _, mark := range rootMarks {
			if _, err := os.Stat(filepath.Join(cur, mark)); err == nil {
				return cur
			}
		}
	}
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err == nil {
		if root := strings.TrimSpace(string(out)); root != "" {
			return root
		}
	}
	return dir
}

// tools — способность «код»: шесть вопросов, на которые агент отвечает
// карточками вместо содержимого файлов.
func tools(pool *lsp.Pool, srv *server) []tool {
	card := func(c lsp.Card, err error) (string, error) {
		if err != nil && c.Text == "" {
			return "", err
		}
		srv.note(c.Lines, c.Saved, c.WithKnowledge)
		head := "[ярус " + c.Tier + "]"
		if c.Note != "" {
			head += " " + c.Note
		}
		return head + "\n" + c.Text, nil
	}
	ctx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 90*time.Second)
	}
	// known — карточка с приложением из памяти Сёмы: что здесь уже
	// ломалось и каким принципом держится пакет. Одна дверь, один вызов
	known := func(a map[string]any, c lsp.Card, err error) (string, error) {
		if err == nil || c.Text != "" {
			srv.attachKnowledge(&c, str(a, "path"), str(a, "client"))
		}
		return card(c, err)
	}
	return []tool{
		{
			Name:   "symbols",
			Desc:   "Оглавление файла вместо его текста: что объявлено, какого вида и на какой строке, плюс что про это место известно памяти Сёмы. Аргумент path — путь к файлу.",
			Schema: schema(map[string]string{"path": "путь к файлу"}, "path"),
			Run: func(a map[string]any) (string, error) {
				p := str(a, "path")
				c, cancel := ctx()
				defer cancel()
				card, err := pool.Symbols(c, repoRoot(p), p)
				return known(a, card, err)
			},
		},
		{
			Name:   "context",
			Desc:   "Карточка символа: что это, где объявлен, краткое описание, где его зовут и что про него известно памяти Сёмы. Аргументы path и name.",
			Schema: schema(map[string]string{"path": "путь к файлу", "name": "имя символа"}, "path", "name"),
			Run: func(a map[string]any) (string, error) {
				p := str(a, "path")
				c, cancel := ctx()
				defer cancel()
				card, err := pool.Context(c, repoRoot(p), p, str(a, "name"))
				if err == nil && (card.Tier == lsp.TierLSP || card.Tier == lsp.TierTags) {
					markCodeRead(a, p, card.SourceBytes, card.SourceSizeKnown)
				}
				return known(a, card, err)
			},
		},
		{
			Name:   "impact",
			Desc:   "Радиус поражения перед правкой: сколько мест сломается и какие тесты это трогают. Аргументы path и name.",
			Schema: schema(map[string]string{"path": "путь к файлу", "name": "имя символа"}, "path", "name"),
			Run: func(a map[string]any) (string, error) {
				p := str(a, "path")
				c, cancel := ctx()
				defer cancel()
				return card(pool.Impact(c, repoRoot(p), p, str(a, "name")))
			},
		},
		{
			Name: "definition",
			Desc: "Где объявлено имя в этом месте файла. Аргументы path, line (с единицы) и column.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"path":   map[string]any{"type": "string", "description": "путь к файлу"},
				"line":   map[string]any{"type": "number", "description": "строка, считая с единицы"},
				"column": map[string]any{"type": "number", "description": "столбец, считая с нуля"},
			}, "required": []string{"path", "line"}},
			Run: func(a map[string]any) (string, error) {
				p := str(a, "path")
				c, cancel := ctx()
				defer cancel()
				return card(pool.Definition(c, repoRoot(p), p, num(a, "line", 1), num(a, "column", 0)))
			},
		},
		{
			Name: "diagnostics",
			Desc: "Что сломано сейчас, без запуска сборки. Аргумент path; можно передать text — тогда проверяется он, а файл на диске не нужен.",
			Schema: schema(map[string]string{
				"path": "путь к файлу (или условный адрес, если передан text)",
				"text": "содержимое для проверки; пусто — читаем файл",
			}, "path"),
			Run: func(a map[string]any) (string, error) {
				p := str(a, "path")
				c, cancel := ctx()
				defer cancel()
				return card(pool.Diagnostics(c, repoRoot(p), p, str(a, "text")))
			},
		},
		{
			Name:   "search",
			Desc:   "Поиск символа по проекту: отдаёт места, а не содержимое. Аргументы query и path (любой файл проекта, чтобы понять, о каком репозитории речь).",
			Schema: schema(map[string]string{"query": "что ищем", "path": "любой файл проекта"}, "query", "path"),
			Run: func(a map[string]any) (string, error) {
				p := str(a, "path")
				c, cancel := ctx()
				defer cancel()
				return card(pool.Search(c, repoRoot(p), p, str(a, "query")))
			},
		},
		{
			Name:   "agent_status",
			Desc:   "Что умеет агент прямо сейчас: какие языковые серверы установлены, какие подняты, сколько строк не прочитано благодаря карточкам.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{}},
			Run: func(map[string]any) (string, error) {
				var b strings.Builder
				b.WriteString("Языки:\n")
				for _, l := range pool.Registry().Langs() {
					mark := "нет сервера"
					if l.Available() {
						mark = "готов"
					}
					fmt.Fprintf(&b, "  %-12s %-28s %s\n", l.Name, strings.Join(l.Command, " "), mark)
				}
				alive := pool.Alive()
				fmt.Fprintf(&b, "\nПодняты сейчас: %d\n", len(alive))
				for _, a := range alive {
					b.WriteString("  " + a + "\n")
				}
				s := srv.savedNow()
				fmt.Fprintf(&b, "\nОтветов %d · строк в карточках %d · строк не прочитано %d\n",
					s.Calls, s.Cards, s.Lines)
				return b.String(), nil
			},
		},
	}
}

// agentHandlers — способность «код» с той стороны провода: Сёма зовёт то
// же, что и агенты разработки, только по своему соединению.
func agentHandlers(srv *server, client ...string) map[string]semalink.Handler {
	name := desk.AnonymousPermissionClient
	if len(client) != 0 && client[0] != "" {
		name = client[0]
	}
	call := func(toolName string) semalink.Handler {
		return func(ctx context.Context, params json.RawMessage) (any, error) {
			var args map[string]any
			if len(params) > 0 {
				if err := json.Unmarshal(params, &args); err != nil {
					return nil, fmt.Errorf("аргументы не разобраны: %w", err)
				}
			}
			t := srv.byName(toolName)
			if t == nil {
				return nil, fmt.Errorf("агент не умеет %q", toolName)
			}
			if args == nil {
				args = map[string]any{}
			}
			args[permissionClientKey] = name
			text, err := t.Run(args)
			if err != nil {
				return nil, err
			}
			return map[string]any{"text": text}, nil
		}
	}
	out := map[string]semalink.Handler{}
	for _, t := range srv.tools {
		if t.Name != executorName && !isPlanTool(t.Name) && t.Name != "executor_capabilities" && !isMemoryTool(t.Name) {
			out["код."+t.Name] = call(t.Name)
		}
	}
	// «Умения» — тот же список, что видит Codex по MCP: Сёма спрашивает
	// его по каналу, а не по HTTP, и держит справочник свежим.
	// «Экономия» — счёт непрочитанного в цифрах, чтобы Сёма показывал
	// пользу строкой, а не верой на слово.
	out["код.экономия"] = func(ctx context.Context, _ json.RawMessage) (any, error) {
		s := srv.savedNow()
		ct, gr := srv.pool.ToolsReady()
		// «за неделю» — отдельно: по нарастающему итогу не видно, стали
		// ли карточки спрашивать после подсказки в ответе хука
		return map[string]any{"calls": s.Calls, "card_lines": s.Cards, "saved_lines": s.Lines,
			"with_knowledge": s.WithKnowledge, "week": s.savedWeek(),
			"ctags": ct, "grep": gr}, nil
	}
	// «Место» — жив ли символ, на который показывает запись памяти Сёмы.
	// Файлы репозитория видит только эта машина, поэтому спрашивать может
	// лишь агент. Ответ «не знаю» (знаем: false) честнее выдумки: по нему
	// Сёма координату не трогает.
	out["код.место"] = func(ctx context.Context, params json.RawMessage) (any, error) {
		var a struct {
			Roots  []string `json:"корни"`
			Root   string   `json:"корень"`
			File   string   `json:"файл"`
			Symbol string   `json:"символ"`
			Dir    string   `json:"папка"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &a); err != nil {
				return nil, fmt.Errorf("аргументы не разобраны: %w", err)
			}
		}
		if a.Root != "" {
			a.Roots = append(a.Roots, a.Root)
		}
		if a.Dir != "" && a.File == "" {
			// привязка к папке: есть ли ещё такая папка в рабочих корнях
			dir, ok := findDir(a.Roots, a.Dir)
			return map[string]any{"папка": ok, "есть": ok, "знаем": len(a.Roots) > 0, "ярус": "папка", "путь": dir}, nil
		}
		path, ok := findFile(a.Roots, a.File)
		if !ok {
			// файла нет ни в одной рабочей папке — ответ определённый
			// ровно настолько, насколько полон список папок
			return map[string]any{"файл": false, "есть": false, "знаем": len(a.Roots) > 0, "ярус": "файл"}, nil
		}
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		found, known, tier := srv.pool.HasSymbol(c, repoRoot(path), path, a.Symbol)
		return map[string]any{"файл": true, "есть": found, "знаем": known, "ярус": tier, "путь": path}, nil
	}
	// список замораживаем здесь: дальше в реестр добавятся инструменты
	// памяти, а Сёма зовёт агента только по способности «код» — назвать
	// ему то, чего он позвать не может, значит соврать
	names := make([]string, 0, len(srv.tools))
	for _, t := range srv.tools {
		if _, ok := out["код."+t.Name]; ok {
			names = append(names, t.Name)
		}
	}
	out["код.умения"] = func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"tools": names}, nil
	}
	return out
}
