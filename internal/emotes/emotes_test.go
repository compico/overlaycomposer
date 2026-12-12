package emotes

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParse7TV(t *testing.T) {
	user := `{"emote_set":{"emotes":[
		{"id":"60ae958e229664e8667aea38","name":"catJAM","flags":0,"data":{"flags":0,"animated":true}},
		{"id":"01ABCDEF","name":"RainTime","flags":0,"data":{"flags":256}},
		{"id":"01ZERO","name":"Over","flags":1,"data":{"flags":0}},
		{"id":"bad/id","name":"Evil","flags":0},
		{"id":"01SPACE","name":"two words"}]}}`
	got, err := parse7TV([]byte(user), false)
	if err != nil || len(got) != 3 {
		t.Fatalf("%v %+v", err, got)
	}
	if got[0].URL != "https://cdn.7tv.app/emote/60ae958e229664e8667aea38/3x.webp" || got[0].Provider != Provider7TV || got[0].ZeroWidth {
		t.Fatalf("catJAM: %+v", got[0])
	}
	if !got[1].ZeroWidth || !got[2].ZeroWidth {
		t.Fatalf("нулевая ширина: %+v %+v", got[1], got[2])
	}
	if g, err := parse7TV([]byte(`{"emote_set":null}`), false); err != nil || len(g) != 0 {
		t.Fatalf("набора нет: %v %+v", err, g)
	}
	if g, err := parse7TV([]byte(`{"emotes":[{"id":"G1","name":"Glob"}]}`), true); err != nil || len(g) != 1 || g[0].Name != "Glob" {
		t.Fatalf("global: %v %+v", err, g)
	}
	if _, err := parse7TV([]byte(`[`), true); err == nil {
		t.Fatal("битый JSON — ошибка")
	}
}

func TestParseBTTV(t *testing.T) {
	g, err := parseBTTV([]byte(`[{"id":"54fa925e01e468494b85b54d","code":"OMGScoots","imageType":"png"},{"id":"5849c9a4f52be01a7ee5f79d","code":"cvHazmat"},{"id":"x/y","code":"Bad"}]`), true)
	if err != nil || len(g) != 2 || g[0].URL != "https://cdn.betterttv.net/emote/54fa925e01e468494b85b54d/3x.webp" || g[0].ZeroWidth || !g[1].ZeroWidth {
		t.Fatalf("%v %+v", err, g)
	}
	c, err := parseBTTV([]byte(`{"channelEmotes":[{"id":"a1","code":"Mine"}],"sharedEmotes":[{"id":"b2","code":"Shared"}]}`), false)
	if err != nil || len(c) != 2 || c[0].Name != "Mine" || c[1].Name != "Shared" {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestParseFFZ(t *testing.T) {
	g, err := parseFFZ([]byte(`{"default_sets":[3],"sets":{"3":{"emoticons":[
		{"id":28136,"name":"ZrehplaR","urls":{"1":"//cdn.frankerfacez.com/emote/28136/1","2":"//cdn.frankerfacez.com/emote/28136/2","4":"//cdn.frankerfacez.com/emote/28136/4"}},
		{"id":5,"name":"Evil","urls":{"1":"https://evil.example/emote/5/1"}},
		{"id":6,"name":"Http","urls":{"1":"http://cdn.frankerfacez.com/emote/6/1"}}]},"9":{"emoticons":[{"id":7,"name":"Other","urls":{"1":"//cdn.frankerfacez.com/emote/7/1"}}]}}}`), true)
	if err != nil || len(g) != 1 || g[0].Name != "ZrehplaR" || g[0].URL != "https://cdn.frankerfacez.com/emote/28136/4" || g[0].ID != "28136" {
		t.Fatalf("%v %+v", err, g)
	}
	c, err := parseFFZ([]byte(`{"room":{"set":77},"sets":{"77":{"emoticons":[{"id":8,"name":"Room","urls":{"1":"//cdn.frankerfacez.com/emote/8/1"}}]}}}`), false)
	if err != nil || len(c) != 1 || c[0].Name != "Room" {
		t.Fatalf("%v %+v", err, c)
	}
}

// fakeGet отдаёт заготовленные ответы; нет ответа — ErrNotFound (как 404), ошибка — «сервис упал».
type fakeGet struct {
	mu    sync.Mutex
	pages map[string]string
	fail  map[string]bool
	calls []string
}

func (f *fakeGet) get(_ context.Context, u string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, u)
	if f.fail[u] {
		return nil, errors.New("boom")
	}
	if p, ok := f.pages[u]; ok {
		return []byte(p), nil
	}
	return nil, ErrNotFound
}

func (f *fakeGet) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("не дождались: " + what)
}

func TestSplitPriorityAndText(t *testing.T) {
	f := &fakeGet{pages: map[string]string{
		"https://7tv.io/v3/emote-sets/global":                `{"emotes":[{"id":"G7","name":"Same"},{"id":"G8","name":"OnlyGlobal"}]}`,
		"https://api.betterttv.net/3/cached/emotes/global":   `[{"id":"gb1","code":"Same"},{"id":"gb2","code":"BttvOnly"}]`,
		"https://7tv.io/v3/users/twitch/42":                  `{"emote_set":{"emotes":[{"id":"C7","name":"Same"},{"id":"Z1","name":"Hat","flags":1}]}}`,
		"https://api.betterttv.net/3/cached/users/twitch/42": `{"channelEmotes":[{"id":"cb1","code":"Same"},{"id":"cb2","code":"Same2"}],"sharedEmotes":[]}`,
		"https://api.frankerfacez.com/v1/room/id/42":         `{"room":{"set":1},"sets":{"1":{"emoticons":[{"id":9,"name":"Same2","urls":{"1":"//cdn.frankerfacez.com/emote/9/1"}}]}}}`,
	}}
	r := New(f.get)
	defer r.Close()
	waitFor(t, "глобальный набор", func() bool { return len(r.Split("", "OnlyGlobal")) == 1 && r.Split("", "OnlyGlobal")[0].Emote != nil })
	r.Split("42", "x") // запускает загрузку набора канала
	waitFor(t, "набор канала", func() bool { s := r.Split("42", "Hat"); return len(s) == 1 && s[0].Emote != nil })

	segs := r.Split("42", "hi  Same\tSame2 plain OnlyGlobal  BttvOnly Hat!")
	var desc []string
	for _, s := range segs {
		if s.Emote != nil {
			desc = append(desc, s.Emote.Provider+":"+s.Emote.ID)
		} else {
			desc = append(desc, "T"+s.Text)
		}
	}
	want := []string{"Thi  ", "7tv:C7", "T\t", "bttv:cb2", "T plain ", "7tv:G8", "T  ", "bttv:gb2", "T Hat!"}
	// Same2 есть у BTTV и FFZ канала: приоритет BTTV над FFZ
	if !reflect.DeepEqual(desc, want) {
		t.Fatalf("\n got %q\nwant %q", desc, want)
	}
	// зеро-ширина и склейка текста без смайлов
	if s := r.Split("42", "Hat"); !s[0].Emote.ZeroWidth {
		t.Fatalf("Hat — нулевой ширины: %+v", s[0].Emote)
	}
	if s := r.Split("42", "nothing here"); len(s) != 1 || s[0].Text != "nothing here" || s[0].Emote != nil {
		t.Fatalf("%+v", s)
	}
	// другой канал: только глобальный набор
	if s := r.Split("", "Same"); s[0].Emote == nil || s[0].Emote.ID != "G7" {
		t.Fatalf("глобальный Same: 7TV главнее BTTV: %+v", s)
	}
	if r.Split("", "") != nil {
		t.Fatal("пустой текст — nil")
	}
}

func TestSplitUnloadedKeepsText(t *testing.T) {
	block := make(chan struct{})
	r := New(func(ctx context.Context, u string) ([]byte, error) {
		select {
		case <-block:
		case <-ctx.Done():
		}
		return nil, ErrNotFound
	})
	defer r.Close()
	defer close(block)
	if s := r.Split("42", "KEKW Kappa"); len(s) != 1 || s[0].Text != "KEKW Kappa" {
		t.Fatalf("пока набор не загружен, слова остаются текстом: %+v", s)
	}
}

func TestSplitBadRoomUsesOnlyGlobal(t *testing.T) {
	f := &fakeGet{pages: map[string]string{}}
	r := New(f.get)
	defer r.Close()
	waitFor(t, "глобальные запросы", func() bool { return f.count() == 3 })
	r.Split("../../etc", "x")
	r.Split("abc", "x")
	time.Sleep(50 * time.Millisecond)
	for _, c := range f.calls {
		if strings.Contains(c, "etc") || strings.Contains(c, "abc") {
			t.Fatalf("id канала не из цифр не должен попасть в адрес: %s", c)
		}
	}
}

func TestLoadFailureKeepsOldSetAndRetries(t *testing.T) {
	f := &fakeGet{pages: map[string]string{"https://7tv.io/v3/emote-sets/global": `{"emotes":[{"id":"G7","name":"Old"}]}`}}
	r := New(f.get)
	defer r.Close()
	waitFor(t, "набор", func() bool { s := r.Split("", "Old"); return s[0].Emote != nil })
	// набор устарел, а сервисы упали: старый набор не теряется, повтор назначается скоро
	now := time.Now()
	r.mu.Lock()
	r.now = func() time.Time { return now.Add(7 * time.Hour) }
	r.mu.Unlock()
	f.mu.Lock()
	f.fail = map[string]bool{"https://7tv.io/v3/emote-sets/global": true, "https://api.betterttv.net/3/cached/emotes/global": true, "https://api.frankerfacez.com/v1/set/global": true}
	f.mu.Unlock()
	before := f.count()
	r.Split("", "Old")
	waitFor(t, "повторная загрузка", func() bool { return f.count() >= before+3 })
	time.Sleep(50 * time.Millisecond)
	if s := r.Split("", "Old"); s[0].Emote == nil {
		t.Fatal("после сбоя прежний набор должен остаться")
	}
}

func TestHTTPGetterHostAllowlist(t *testing.T) {
	g := HTTPGetter(nil)
	for _, u := range []string{"http://7tv.io/v3/emote-sets/global", "https://evil.example/x", "https://7tv.io.evil.example/x", "ftp://7tv.io/x", "::bad"} {
		if _, err := g(context.Background(), u); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: ожидался отказ, получили %v", u, err)
		}
	}
}
