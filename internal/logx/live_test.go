package logx

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestLiveLevelsAndBacklog(t *testing.T) {
	l := newLive(10)
	_, _ = l.Write([]byte("time=2026-12-12T00:00:00Z level=WARN msg=\"proxy: ответ с ошибкой\" status=502\n"))
	_, _ = l.Write([]byte("2026/12/12 00:00:01 plain std log line\r\n\n"))
	_, _ = l.Write([]byte("time=x level=INFO msg=a\ntime=x level=DEBUG msg=b\ntime=x level=ERROR msg=c\n"))
	// слово level= внутри сообщения уровнем не считается
	_, _ = l.Write([]byte("time=x level=INFO msg=\"see level=ERROR below\"\n"))
	back, _, cancel := l.Subscribe()
	defer cancel()
	var got []string
	for _, e := range back {
		got = append(got, e.Level)
	}
	if strings.Join(got, ",") != "WARN,LOG,INFO,DEBUG,ERROR,INFO" {
		t.Fatalf("%v", got)
	}
	if back[0].Seq != 1 || back[5].Seq != 6 || !strings.Contains(back[0].Line, "502") {
		t.Fatalf("%+v", back)
	}
}

func TestLiveRingKeepsLastAndSubscribersGetNew(t *testing.T) {
	l := newLive(3)
	for i := 1; i <= 5; i++ {
		_, _ = l.Write([]byte(fmt.Sprintf("level=INFO msg=m%d\n", i)))
	}
	back, ch, cancel := l.Subscribe()
	if len(back) != 3 || !strings.HasSuffix(back[0].Line, "m3") || back[2].Seq != 5 {
		t.Fatalf("%+v", back)
	}
	_, _ = l.Write([]byte("level=WARN msg=m6\n"))
	select {
	case e := <-ch:
		if e.Seq != 6 || e.Level != "WARN" {
			t.Fatalf("%+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("строка не пришла подписчику")
	}
	cancel()
	cancel() // повторная отмена безопасна
	_, _ = l.Write([]byte("level=INFO msg=m7\n"))
	if len(l.subs) != 0 {
		t.Fatal("подписчик должен быть снят")
	}
	if len(ch) != 0 {
		t.Fatal("после отмены строки не приходят")
	}
}

func TestLiveSlowSubscriberDoesNotBlock(t *testing.T) {
	l := newLive(10)
	_, ch, cancel := l.Subscribe()
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < liveSubQueue*3; i++ {
			_, _ = l.Write([]byte("level=INFO msg=x\n"))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Write завис на медленном подписчике")
	}
	if len(ch) != liveSubQueue {
		t.Fatalf("очередь подписчика: %d", len(ch))
	}
}

func TestLiveTruncatesLongAndBadUTF8(t *testing.T) {
	l := newLive(5)
	_, _ = l.Write([]byte("level=INFO msg=" + strings.Repeat("я", 5000) + "\n"))
	_, _ = l.Write([]byte("level=INFO msg=\xff\xfe\n"))
	back, _, cancel := l.Subscribe()
	defer cancel()
	if len(back[0].Line) > liveMaxLine+len("…") || !utf8.ValidString(back[0].Line) || !strings.HasSuffix(back[0].Line, "…") {
		t.Fatalf("длинная строка не обрезана: %d", len(back[0].Line))
	}
	if !utf8.ValidString(back[1].Line) || strings.ContainsRune(back[1].Line, 0xff) {
		t.Fatalf("битые байты должны заменяться: %q", back[1].Line)
	}
}
