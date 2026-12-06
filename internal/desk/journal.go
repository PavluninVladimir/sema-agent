package desk

// Журнал жителя для окна приложения у часов: строки agent.log, разложенные
// по разделам и уровням. Раскладывает житель — он знает свои сообщения и
// меняет их вместе с этой таблицей; приложение только рисует и фильтрует.
// Отдельного файла журнала нет: под launchd всё, что житель пишет в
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

// sectionRules — раздел по началу строки (без регистра). Порядок важен:
// «приложение у часов: поставлено» — это обновление, остальное про
// приложение — уведомления.
var sectionRules = []struct {
	section  string
	prefixes []string
}{
	{SectionUpdate, []string{"обновление", "приложение у часов: поставлено", "приложение у часов говорит протоколом"}},
	{SectionLink, []string{"связь с сёмой", "местная дверь", "демон ", "удостоверение", "способность", "роль ", "сёма закрепил роль", "сёма-агент слушает"}},
	{SectionMemory, []string{"заметка от", "память:", "принципы из"}},
	{SectionCode, []string{"языковой сервер"}},
	{SectionNotify, []string{"уведомления:", "значок", "приложение у часов", "рабочего стола"}},
	{SectionGate, []string{"шлюз:"}},
}

// errorMarks — строка про то, что не сделано. warnMarks — про то, что
// пошло не так, но само поправится: обрыв связи, повтор.
var (
	errorMarks = []string{"не дошла", "не дошли", "не вышло", "не удалось", "— отказ", "не разобран",
		"не найден", "не поднялся", "не зарегистрирован", "сумма не сошлась", "не показал", "не понят",
		"не распознан", "не ответил", "не собрался", "не подписан", "ошибка", "panic", "error", "failed"}
	warnMarks = []string{"eof", "connection refused", "reset by peer", "попробую через", "timeout",
		"нет ответа", "закрываю", "неудачн", "отсеял", "dial tcp", "read tcp", "не спросили", "no route", "молчит"}
)

// Classify — раздел и уровень строки журнала (без даты и времени).
func Classify(text string) (section, level string) {
	low := strings.ToLower(strings.TrimSpace(text))
	section = SectionOther
	for _, r := range sectionRules {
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
		m := stamp.FindStringSubmatch(line)
		if m == nil {
			if n := len(out); n > 0 {
				if len([]rune(out[n-1].Text)) < journalMaxText {
					out[n-1].Text = clip(out[n-1].Text+"\n"+line, journalMaxText)
				}
				continue
			}
			sec, lvl := Classify(line)
			out = append(out, Entry{Section: sec, Level: lvl, Text: clip(line, journalMaxText)})
			continue
		}
		text := m[5]
		sec, lvl := Classify(text)
		out = append(out, Entry{At: m[1] + "-" + m[2] + "-" + m[3] + " " + m[4], Section: sec, Level: lvl,
			Text: clip(text, journalMaxText)})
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
