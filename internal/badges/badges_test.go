package badges

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

const (
	subURL = "https://static-cdn.jtvnw.net/badges/v1/aaaa-1111/3"
	modURL = "https://static-cdn.jtvnw.net/badges/v1/bbbb-2222/3"
)

type fake struct {
	mu    sync.Mutex
	sets  map[string][]Set
	err   map[string]error
	calls []string
}

func (f *fake) fetch(_ context.Context, room string) ([]Set, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, room)
	if e := f.err[room]; e != nil {
		return nil, e
	}
	return f.sets[room], nil
}

func (f *fake) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("не дождались: " + what)
}

func TestResolveChannelOverGlobalAndOrder(t *testing.T) {
	f := &fake{sets: map[string][]Set{
		"": {{ID: "moderator", Versions: []Version{{ID: "1", Title: "Moderator", URL: modURL}}},
			{ID: "subscriber", Versions: []Version{{ID: "0", Title: "Global sub", URL: "https://static-cdn.jtvnw.net/badges/v1/gggg/3"}}}},
		"42": {{ID: "subscriber", Versions: []Version{{ID: "12", Title: "12-Month Subscriber", URL: subURL}}}},
	}}
	r := New(f.fetch)
	defer r.Close()
	waitFor(t, "глобальные", func() bool { return len(r.Resolve("", "moderator/1")) == 1 })
	r.Resolve("42", "x/1")
	waitFor(t, "канал", func() bool { return len(r.Resolve("42", "subscriber/12")) == 1 })

	got := r.Resolve("42", "subscriber/12,moderator/1,unknown/1,subscriber/0,bad,")
	if len(got) != 3 || got[0].Set != "subscriber" || got[0].Version != "12" || got[0].URL != subURL || got[0].Title != "12-Month Subscriber" ||
		got[1].Set != "moderator" || got[2].Version != "0" {
		t.Fatalf("%+v", got)
	}
	if r.Resolve("42", "") != nil {
		t.Fatal("пустой тег — nil")
	}
}

func TestResolveRejectsBadURLsAndNames(t *testing.T) {
	f := &fake{sets: map[string][]Set{"": {
		{ID: "evil", Versions: []Version{{ID: "1", URL: "https://evil.example/badges/v1/x/3"}, {ID: "2", URL: "http://static-cdn.jtvnw.net/badges/v1/x/3"},
			{ID: "3", URL: "https://static-cdn.jtvnw.net/badges/v1/x/3?q=1"}, {ID: "4", URL: "https://static-cdn.jtvnw.net/badges/v1/x/9"}}},
		{ID: "bad/set", Versions: []Version{{ID: "1", URL: subURL}}},
		{ID: "ok", Versions: []Version{{ID: "a/b", URL: subURL}, {ID: "1", URL: subURL}}},
	}}}
	r := New(f.fetch)
	defer r.Close()
	waitFor(t, "загрузка", func() bool { return len(r.Resolve("", "ok/1")) == 1 })
	if got := r.Resolve("", "evil/1,evil/2,evil/3,evil/4,ok/a/b"); len(got) != 0 {
		t.Fatalf("негодные ссылки и имена не принимаются: %+v", got)
	}
}

func TestBadRoomIDOnlyGlobal(t *testing.T) {
	f := &fake{sets: map[string][]Set{}}
	r := New(f.fetch)
	defer r.Close()
	waitFor(t, "глобальные", func() bool { return f.count() == 1 })
	r.Resolve("../x", "a/1")
	r.Resolve("abc", "a/1")
	time.Sleep(50 * time.Millisecond)
	if f.count() != 1 {
		t.Fatalf("id канала не из цифр не загружается: %v", f.calls)
	}
}

func TestFailureKeepsOldSetAndRetries(t *testing.T) {
	f := &fake{sets: map[string][]Set{"": {{ID: "moderator", Versions: []Version{{ID: "1", URL: modURL}}}}}}
	r := New(f.fetch)
	defer r.Close()
	waitFor(t, "набор", func() bool { return len(r.Resolve("", "moderator/1")) == 1 })
	now := time.Now()
	r.mu.Lock()
	r.now = func() time.Time { return now.Add(7 * time.Hour) }
	r.mu.Unlock()
	f.mu.Lock()
	f.err = map[string]error{"": errors.New("boom")}
	f.mu.Unlock()
	before := f.count()
	r.Resolve("", "moderator/1")
	waitFor(t, "повторная загрузка", func() bool { return f.count() > before })
	time.Sleep(50 * time.Millisecond)
	if len(r.Resolve("", "moderator/1")) != 1 {
		t.Fatal("после сбоя прежний набор должен остаться")
	}
	// сбой первой загрузки не оставляет nil: тот же ключ повторяется только после retryTTL
	f2 := &fake{err: map[string]error{"": errors.New("down")}}
	r2 := New(f2.fetch)
	defer r2.Close()
	waitFor(t, "первый сбой", func() bool { return f2.count() == 1 })
	time.Sleep(50 * time.Millisecond)
	r2.Resolve("", "a/1")
	time.Sleep(50 * time.Millisecond)
	if f2.count() != 1 {
		t.Fatalf("повтор раньше retryTTL: %d", f2.count())
	}
}
