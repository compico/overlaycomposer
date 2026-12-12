package logx

import (
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	liveCap      = 2000 // сколько последних строк хранится для страницы логов
	liveMaxLine  = 4096 // длиннее строку обрезаем: страница не должна тонуть в одной записи
	liveSubQueue = 512  // очередь одного подписчика; медленному строки отбрасываются
)

// Entry — строка лога для страницы /logs.
type Entry struct {
	Seq   uint64 `json:"seq"`
	Level string `json:"level"` // DEBUG, INFO, WARN, ERROR; LOG — строки стандартного log без уровня
	Line  string `json:"line"`
}

var levelRe = regexp.MustCompile(`(?:^|\s)level=(DEBUG|INFO|WARN|ERROR)\b`)

// Live — кольцо последних строк лога и рассылка новых подписчикам. Write никогда не блокируется: он вызывается под
// замком slog-обработчика, и медленный подписчик не должен задерживать остальной код.
type Live struct {
	mu   sync.Mutex
	cap  int
	ring []Entry
	next uint64
	subs map[int]chan Entry
	id   int
}

func newLive(capacity int) *Live {
	return &Live{cap: capacity, subs: map[int]chan Entry{}}
}

// Hub — общий поток строк лога процесса: в него пишет Init.
var Hub = newLive(liveCap)

// Write разбирает записанное на строки (slog.TextHandler и log пишут по строке за вызов) и раздаёт их.
func (l *Live) Write(p []byte) (int, error) {
	for _, line := range strings.Split(string(p), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		l.add(line)
	}
	return len(p), nil
}

func (l *Live) add(line string) {
	if len(line) > liveMaxLine {
		cut := liveMaxLine
		for cut > 0 && !utf8.RuneStart(line[cut]) { // не режем символ посередине
			cut--
		}
		line = line[:cut] + "…"
	}
	line = strings.ToValidUTF8(line, "�")
	level := "LOG"
	head := line
	if len(head) > 120 {
		head = head[:120]
	}
	if m := levelRe.FindStringSubmatch(head); m != nil {
		level = m[1]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next++
	e := Entry{Seq: l.next, Level: level, Line: line}
	if len(l.ring) >= l.cap {
		copy(l.ring, l.ring[1:])
		l.ring[len(l.ring)-1] = e
	} else {
		l.ring = append(l.ring, e)
	}
	for _, ch := range l.subs {
		select {
		case ch <- e:
		default: // подписчик не успевает: строка ему пропадает, логирование не ждёт
		}
	}
}

// Subscribe возвращает накопленные строки и канал новых. Накопленное и подписка берутся под одним замком: между ними
// ничего не теряется и не дублируется. cancel можно вызывать повторно.
func (l *Live) Subscribe() (backlog []Entry, ch <-chan Entry, cancel func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := make(chan Entry, liveSubQueue)
	l.id++
	id := l.id
	l.subs[id] = c
	backlog = append([]Entry(nil), l.ring...)
	var once sync.Once
	return backlog, c, func() {
		once.Do(func() {
			l.mu.Lock()
			delete(l.subs, id)
			l.mu.Unlock()
		})
	}
}
