package main

import (
	"fmt"
	"strings"
)

type codeHit struct {
	p     fragment
	score float64
}

func codeAddress(p fragment) string {
	return fmt.Sprintf("%s:%d %s", p.File, p.Line, p.Name)
}

// visible и names содержат только доступную роли часть индекса. Пустой
// адрес в names означает неоднозначное имя. Упоминание не доказывает вызов.
func codeEdges(visible []fragment, first fragment, names map[string]string, limit int) string {
	var b strings.Builder
	seen := map[string]bool{}
	add := func(edge string) {
		if len(edge) <= limit-b.Len() {
			b.WriteString(edge)
		}
	}
	for _, w := range words.FindAllString(first.Text, -1) {
		if w == first.Name || seen[w] || names[w] == "" {
			continue
		}
		add(fmt.Sprintf("≈ %s → %s\n", w, names[w]))
		seen[w] = true
		if len(seen) == 4 {
			break
		}
	}
	if first.Name == "" || names[first.Name] == "" || limit-b.Len() < 12 {
		return b.String()
	}
	// Обратный поиск ограничен одним проходом по уже отфильтрованным
	// фрагментам. Полные тела мест использования модели не нужны.
	found := 0
	for _, p := range visible {
		if p.Name == first.Name || !strings.Contains(p.Text, first.Name) {
			continue
		}
		for _, w := range words.FindAllString(p.Text, -1) {
			if w == first.Name {
				add("≈ " + first.Name + " ← " + codeAddress(p) + "\n")
				found++
				break
			}
		}
		if found == 3 {
			break
		}
	}
	return b.String()
}

func packCodeContext(visible []fragment, hits []codeHit, names map[string]string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(hits) == 0 {
		return clipBytes("Совпадений нет", limit)
	}
	first := hits[0].p
	head := "\n" + codeAddress(first) + "\n"
	if len(head) > limit {
		return clipBytes("Недостаточно места для адреса", limit)
	}
	// Несколько следующих адресов переживают даже очень длинное первое тело.
	remaining := 0
	seen := map[string]bool{head: true}
	reserved := min(limit/3, (limit-len(head))/2)
	for _, h := range hits[1:] {
		if len(seen) >= 7 || remaining >= reserved {
			break
		}
		header := "\n" + codeAddress(h.p) + "\n"
		if seen[header] {
			continue
		}
		if remaining+len(header) > reserved {
			break
		}
		remaining += len(header)
		seen[header] = true
	}
	var b strings.Builder
	// У каждого тела собственный заголовок. Резерв освобождаем по мере вывода.
	emitted := map[string]bool{}
	bodies := map[string]bool{}
	for i, h := range hits {
		header := "\n" + codeAddress(h.p) + "\n"
		if emitted[header] {
			continue
		}
		if i > 0 && seen[header] {
			remaining -= len(header)
		}
		if b.Len()+len(header)+remaining > limit {
			break
		}
		emitted[header] = true
		b.WriteString(header)
		if i == 0 {
			b.WriteString(codeEdges(visible, first, names, (limit-b.Len()-remaining)/2))
		}
		if !bodies[h.p.Text] {
			b.WriteString(clipBytes(h.p.Text, limit-b.Len()-remaining))
			bodies[h.p.Text] = true
		}
	}
	return b.String()
}
