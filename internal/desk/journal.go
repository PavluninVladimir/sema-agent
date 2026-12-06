package desk

// Журнал агента для окна приложения: строки agent.log, разложенные
// по разделам и уровням. Раскладывает агент — он знает свои сообщения и
// меняет их вместе с этой таблицей; приложение только рисует и фильтрует.
// Отдельного файла журнала нет: под launchd всё, что агент пишет в
// журнал, и так лежит в agent.log, а второй файл разошёлся бы с первым.

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"regexp"
	"strings"
)

// Entry — запись журнала в окне приложения.
type Entry struct {
	At      string `json:"время,omitempty"` // «2026-09-07 07:39:04»
	Section string `json:"раздел"`
	Level   string `json:"уровень"`
	Text    string `json:"текст"`
	// Fix — где это чинится, если чинится настройкой: в окне у записи
	// кнопка, которая открывает нужный экран
	Fix *Fix `json:"настроить,omitempty"`
}

// Fix — кнопка «настроить» у записи: подпись и экран Сёмы (адрес, как в
// #screen=…) или «macos:…» — системные настройки, их открывает само
// приложение.
type Fix struct {
	Label  string `json:"подпись"`
	Screen string `json:"экран"`
}

// Экраны, где чинится то, о чём пишет журнал.
const (
	ScreenMemoryAreas  = "memory~areas"
	ScreenAgents       = "settings:agents"
	ScreenMacNotifying = "macos:notifications"
)

var capDenied = regexp.MustCompile(`агенту «([^»]+)» не разрешена`)

// FixFor — где чинится то, о чём строка: области памяти выдаются на
// «Памяти», способности — на экране агента, уведомления macOS — в
// системных настройках. Строке, которую настройкой не исправить (обрыв
// связи, нет сети), кнопки нет.
func FixFor(text string) *Fix {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "области памяти не выданы"),
		strings.Contains(low, "область памяти") && strings.Contains(low, "не выдана"):
		return &Fix{Label: "Выдать области памяти", Screen: ScreenMemoryAreas}
	case capDenied.MatchString(text):
		name := capDenied.FindStringSubmatch(text)[1]
		return &Fix{Label: "Разрешить способность", Screen: ScreenAgents + "@" + name + "~caps"}
	case strings.Contains(low, "агенту доступна только память"):
		return &Fix{Label: "Способности агента", Screen: ScreenAgents}
	case strings.Contains(low, "notifications are not allowed"):
		return &Fix{Label: "Разрешить уведомления", Screen: ScreenMacNotifying}
	}
	return nil
}

// Разделы и уровни — ровно те слова, что видит человек в окне.
const (
	SectionLink    = "связь"
	SectionMemory  = "память"
	SectionCode    = "код"
	SectionUpdate  = "обновления"
	SectionNotify  = "уведомления"
	SectionGate    = "шлюз"
	SectionOther   = "прочее"
	LevelError     = "ошибка"
	LevelWarn      = "внимание"
	LevelOK        = "обычное"
	journalMaxRead = 4 << 20
	// JournalMaxEntries — больше этого за один ответ не отдаётся: окно
	// держит свежие записи, а весь файл открывается кнопкой
	JournalMaxEntries = 5000
	journalMaxText    = 2000
)

// sectionRules — раздел по началу строки (без регистра). Строки про
// приложение разбирает appSection: установка и смена версии — обновления,
// остальное — уведомления. «Приложение у часов» и «значок у часов» — как
// это называлось до 6 декабря 2026: старые строки журнала остаются в файле.
var sectionRules = []struct {
	section  string
	prefixes []string
}{
	{SectionUpdate, []string{"обновление"}},
	{SectionLink, []string{"связь с сёмой", "адрес сёмы", "местная дверь", "демон ", "удостоверение", "способность", "роль ", "сёма закрепил роль", "сёма-агент слушает"}},
	{SectionMemory, []string{"заметка от", "память:", "принципы из"}},
	{SectionCode, []string{"языковой сервер"}},
	{SectionNotify, []string{"уведомления:", "значок", "рабочего стола"}},
	{SectionGate, []string{"шлюз:"}},
}

// appSection — раздел строки про приложение; не про приложение — «прочее».
func appSection(low string) string {
	if !strings.HasPrefix(low, "приложение") {
		return SectionOther
	}
	for _, m := range []string{"поставлено", "→", "говорит протоколом"} {
		if strings.Contains(low, m) {
			return SectionUpdate
		}
	}
	return SectionNotify
}

// errorMarks — строка про то, что не сделано. warnMarks — про то, что
// пошло не так, но само поправится: обрыв связи, повтор.
var (
	errorMarks = []string{"не дошла", "не дошли", "не вышло", "не удалось", "— отказ", "не разобран",
		"не найден", "не поднялся", "не зарегистрирован", "сумма не сошлась", "не показал", "не понят",
		"не распознан", "не ответил", "не собрался", "не подписан", "ошибка", "panic", "error", "failed"}
	warnMarks = []string{"eof", "connection refused", "reset by peer", "попробую через", "timeout",
		"нет ответа", "закрываю", "неудачн", "отсеял", "dial tcp", "read tcp", "не спросили", "no route", "молчит",
		// область памяти не выдана — решение человека, а не сбой
		"не выдан",
		// предупреждение macOS приложению: работе не мешает, но чинить надо
		"warning"}
)

// Classify — раздел и уровень строки журнала (без даты и времени).
func Classify(text string) (section, level string) {
	low := strings.ToLower(strings.TrimSpace(text))
	section = appSection(low)
	for _, r := range sectionRules {
		if section != SectionOther {
			break
		}
		for _, p := range r.prefixes {
			if strings.HasPrefix(low, p) {
				section = r.section
				break
			}
		}
		if section != SectionOther {
			break
		}
	}
	for _, m := range errorMarks {
		if strings.Contains(low, m) {
			return section, LevelError
		}
	}
	for _, m := range warnMarks {
		if strings.Contains(low, m) {
			return section, LevelWarn
		}
	}
	// «связь с Сёмой: …» без «установлена» — это обрыв, даже если слова
	// ошибки незнакомые
	if section == SectionLink && strings.HasPrefix(low, "связь с сёмой:") {
		return section, LevelWarn
	}
	return section, LevelOK
}

var stamp = regexp.MustCompile(`^(\d{4})/(\d{2})/(\d{2}) (\d{2}:\d{2}:\d{2}) (.*)$`)

// appleStamp — строка, которую macOS пишет от имени приложения (NSLog):
// «2026-12-06 20:11:37.164 SemaDesk[20018:23391769] WARNING: …». Вывод
// приложения агент переписывает своим журналом (appLog), но такие строки
// уже лежат в файлах: без разбора они шли в «Прочее» без времени.
var appleStamp = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}:\d{2})\.\d+ \S+\[\d+:[0-9a-fx]+\] (.*)$`)

// appText — строка приложения без отметки macOS: время ставит журнал агента.
func appText(line string) string {
	if m := appleStamp.FindStringSubmatch(line); m != nil {
		return m[3]
	}
	return line
}

// ParseJournal — записи из строк журнала. Строка без даты (продолжение
// многострочного сообщения) дописывается к предыдущей записи.
func ParseJournal(r io.Reader) []Entry {
	var out []Entry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			continue
		}
		if a := appleStamp.FindStringSubmatch(line); a != nil {
			text := "приложение: " + a[3]
			sec, lvl := Classify(text)
			out = append(out, Entry{At: a[1] + " " + a[2], Section: sec, Level: lvl,
				Text: clip(text, journalMaxText), Fix: FixFor(text)})
			continue
		}
		m := stamp.FindStringSubmatch(line)
		if m == nil {
			if n := len(out); n > 0 {
				if len([]rune(out[n-1].Text)) < journalMaxText {
					out[n-1].Text = clip(out[n-1].Text+"\n"+line, journalMaxText)
				}
				continue
			}
			sec, lvl := Classify(line)
			out = append(out, Entry{Section: sec, Level: lvl, Text: clip(line, journalMaxText), Fix: FixFor(line)})
			continue
		}
		text := m[5]
		sec, lvl := Classify(text)
		out = append(out, Entry{At: m[1] + "-" + m[2] + "-" + m[3] + " " + m[4], Section: sec, Level: lvl,
			Text: clip(text, journalMaxText), Fix: FixFor(text)})
	}
	return out
}

// ReadJournal — записи файла после смещения after и новое смещение (после
// последней целой строки). after < 0 или за концом файла (файл начат
// заново) — хвост файла, и fresh = true: окно должно забыть прежнее.
func ReadJournal(path string, after int64, limit int) (entries []Entry, end int64, fresh bool, err error) {
	if limit <= 0 || limit > JournalMaxEntries {
		limit = JournalMaxEntries
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, after, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, after, false, err
	}
	size := st.Size()
	start := after
	if after < 0 || after > size {
		fresh = true
		start = 0
	}
	if size-start > journalMaxRead {
		start = size - journalMaxRead
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return nil, after, fresh, err
	}
	// хвост, начатый с середины строки, — с первой целой
	if start > 0 && start != after {
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		}
	}
	// недописанная строка подождёт следующего раза
	last := bytes.LastIndexByte(buf, '\n')
	if last < 0 {
		return nil, start, fresh, nil
	}
	end = size - int64(len(buf)) + int64(last) + 1
	entries = ParseJournal(bytes.NewReader(buf[:last+1]))
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, end, fresh, nil
}
