package desk

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Строки из настоящего журнала агента ложатся в свой раздел и уровень.
func TestClassifyRealLines(t *testing.T) {
	cases := []struct{ text, section, level string }{
		{"связь с Сёмой установлена: sema.local:8766", SectionLink, LevelOK},
		{"связь с Сёмой: EOF (попробую через 1m4s)", SectionLink, LevelWarn},
		{"связь с Сёмой: read tcp4 192.0.2.27:60831->192.0.2.14:8766: read: connection reset by peer", SectionLink, LevelWarn},
		{"связь с Сёмой: dial tcp4 192.0.2.34:8766: connect: connection refused (попробую через 2s)", SectionLink, LevelWarn},
		{"связь с Сёмой: на пинг нет ответа 30s — закрываю соединение", SectionLink, LevelWarn},
		{"местная дверь агента: /Users/x/.sema-agent/agent.sock", SectionLink, LevelOK},
		{"адрес Сёмы для браузера: https://sema.example.org", SectionLink, LevelOK},
		{"заметка от «Codex» в /repo/mikrotik: 58 знаков", SectionMemory, LevelOK},
		{"заметка от «Claude Code» в /repo/sema не дошла: память Сёмы не ответила: заметка не сохранена: области памяти не выданы", SectionMemory, LevelError},
		{"память: memory_recall от «pi» в /repo — 1200 знаков", SectionMemory, LevelOK},
		{"принципы из /repo/sema/CLAUDE.md не дошли до Сёмы: EOF", SectionMemory, LevelError},
		{"языковой сервер остановлен: тишина", SectionCode, LevelOK},
		{"обновление: ставлю 1.0.2 вместо 1.0.1 (launchd:org.example.semaagent)", SectionUpdate, LevelOK},
		{"обновление 1.0.1 → 1.0.2 не вышло: сумма не сошлась", SectionUpdate, LevelError},
		{"приложение: поставлено 1.0.0", SectionUpdate, LevelOK},
		{"приложение 1.0.0 на связи (протокол 1)", SectionNotify, LevelOK},
		{"уведомления: показал пропущенное: 3", SectionNotify, LevelOK},
		{"значок: помощник не показал (помощник молчит), показываю системой", SectionNotify, LevelError},
		{"шлюз: закрыл 1.2.3.4 на 10m — 5 неудачных входов подряд", SectionGate, LevelWarn},
		// роль агент шлюзом не бывает: эта строка на каждом старте и не беда
		{"способность \"шлюз\" не объявлена Сёме: способность не положена роли «житель»", SectionLink, LevelOK},
		{"что-то новое", SectionOther, LevelOK},
	}
	for _, c := range cases {
		sec, lvl := Classify(c.text)
		if sec != c.section || lvl != c.level {
			t.Errorf("%q: %s/%s, ждали %s/%s", c.text, sec, lvl, c.section, c.level)
		}
	}
}

// Ошибка, которая чинится настройкой, несёт экран, где её чинят; обрыв
// связи — нет: настройкой его не исправить.
func TestFixForRealLines(t *testing.T) {
	cases := []struct{ text, screen string }{
		{"заметка от «Codex» в /repo не дошла: память Сёмы не ответила: заметка не сохранена: области памяти не выданы", ScreenMemoryAreas},
		{`принципы из /repo/CLAUDE.md не дошли до Сёмы: область памяти "код" не выдана — выдать можно на экране «Память»`, ScreenMemoryAreas},
		{"уведомления: пропущенное не спросили: способность «уведомления» агенту «мак» не разрешена — включите её на экране «Агенты»", "settings:agents@мак~caps"},
		{"уведомления: пропущенное не спросили: Сёма не отвечает на «уведомления.лента»: агенту доступна только память", ScreenAgents},
		{"значок: помощник не показал (Notifications are not allowed for this application), показываю системой", ScreenMacNotifying},
		{"связь с Сёмой: dial tcp: lookup sema.local: no such host (попробую через 2s)", ""},
		{"заметка от «Codex» в /repo не дошла: память недоступна: связи с Сёмой нет уже 30s", ""},
	}
	for _, c := range cases {
		got := ""
		if f := FixFor(c.text); f != nil {
			got = f.Screen
			if f.Label == "" {
				t.Errorf("%q: кнопка без подписи", c.text)
			}
		}
		if got != c.screen {
			t.Errorf("%q: экран %q, ждали %q", c.text, got, c.screen)
		}
	}
}

// Хвост журнала, потом только новое; недописанная строка ждёт; файл,
// начатый заново, отдаётся с начала с пометкой.
func TestReadJournalFollowsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	write := func(s string, flag int) {
		f, err := os.OpenFile(path, flag|os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	write("2026/09/07 07:39:04 связь с Сёмой: EOF (попробую через 1m4s)\n"+
		"2026/09/07 07:40:08 связь с Сёмой установлена: sema.local:8766\n"+
		"panic: что-то\n\tстрока стека\n"+
		"2026/09/07 07:41:00 заметка от «Codex» в /r: 8 зна", os.O_TRUNC)

	entries, end, fresh, err := ReadJournal(path, -1, 0)
	if err != nil || !fresh {
		t.Fatalf("первое чтение: fresh=%v err=%v", fresh, err)
	}
	if len(entries) != 2 {
		t.Fatalf("записей %d: %+v", len(entries), entries)
	}
	if entries[0].At != "2026-09-07 07:39:04" || entries[0].Level != LevelWarn {
		t.Fatalf("первая: %+v", entries[0])
	}
	if !strings.Contains(entries[1].Text, "panic: что-то\n\tстрока стека") {
		t.Fatalf("строки без даты не приклеились: %q", entries[1].Text)
	}

	write("ков\n2026/09/07 07:42:00 языковой сервер остановлен: тишина\n", os.O_APPEND)
	entries, end2, fresh, err := ReadJournal(path, end, 0)
	if err != nil || fresh || len(entries) != 2 {
		t.Fatalf("продолжение: %+v fresh=%v err=%v", entries, fresh, err)
	}
	if entries[0].Text != "заметка от «Codex» в /r: 8 знаков" || entries[1].Section != SectionCode {
		t.Fatalf("продолжение: %+v", entries)
	}
	if entries, _, _, _ := ReadJournal(path, end2, 0); len(entries) != 0 {
		t.Fatalf("без нового отдано %d", len(entries))
	}

	write("2026/09/08 08:00:00 местная дверь агента: x\n", os.O_TRUNC)
	entries, _, fresh, err = ReadJournal(path, end2, 0)
	if err != nil || !fresh || len(entries) != 1 {
		t.Fatalf("файл начат заново: %+v fresh=%v err=%v", entries, fresh, err)
	}
}

// Больше предела записей за раз не отдаётся — свежие.
func TestReadJournalKeepsNewest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	var b strings.Builder
	for i := 0; i < 50; i++ {
		b.WriteString("2026/09/07 07:39:04 языковой сервер поднят\n")
	}
	b.WriteString("2026/09/07 08:00:00 связь с Сёмой установлена: x\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _, _, err := ReadJournal(path, -1, 10)
	if err != nil || len(entries) != 10 || entries[9].Section != SectionLink {
		t.Fatalf("%d записей, последняя %+v, %v", len(entries), entries[len(entries)-1], err)
	}
}

// Строка, которую macOS пишет от имени приложения, получает время и
// раздел, а не ложится без времени в «Прочее».
func TestParseJournalAppleLines(t *testing.T) {
	got := ParseJournal(strings.NewReader("2026-12-06 20:11:37.164 SemaDesk[20018:23391769] WARNING: Application performed a reentrant operation in its NSTableView delegate.\n"))
	if len(got) != 1 {
		t.Fatalf("записей %d", len(got))
	}
	e := got[0]
	if e.At != "2026-12-06 20:11:37" || e.Section != SectionNotify || e.Level != LevelWarn ||
		!strings.HasPrefix(e.Text, "приложение: WARNING: Application performed") {
		t.Fatalf("%+v", e)
	}
}

// Вывод приложения ложится в журнал агента своими строками: куски склеиваются
// по концу строки, отметка macOS снимается, подпись «приложение:» ставится.
func TestAppLogWritesLines(t *testing.T) {
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(log.LstdFlags)
	defer func() { log.SetOutput(prev); log.SetFlags(flags) }()

	a := &appLog{}
	_, _ = a.Write([]byte("2026-12-06 20:11:37.164 SemaDesk[1:2] WARN"))
	_, _ = a.Write([]byte("ING: раз\n\nдва\n"))
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("строк %d: %q", len(lines), buf.String())
	}
	for i, want := range []string{"приложение: WARNING: раз", "приложение: два"} {
		if !strings.HasSuffix(lines[i], want) || strings.Contains(lines[i], "SemaDesk[") {
			t.Errorf("строка %d: %q", i, lines[i])
		}
		if got := ParseJournal(strings.NewReader(lines[i] + "\n")); len(got) != 1 || got[0].At == "" {
			t.Errorf("строка %d без времени после разбора: %+v", i, got)
		}
	}
}
