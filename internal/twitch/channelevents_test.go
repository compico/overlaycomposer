package twitch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestParseChannelEvent(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	parse := func(typ, raw string) (ChannelEvent, bool, error) { return parseChannelEvent(typ, []byte(raw), now) }

	ev, ok, err := parse(evFollowType, `{"user_id":"7","user_login":"viewer","user_name":"Viewer","followed_at":"2026-12-04T11:00:00Z"}`)
	if err != nil || !ok || ev.Kind != KindFollow || ev.Login != "viewer" || ev.Name != "Viewer" || !ev.At.Equal(time.Date(2026, 12, 4, 11, 0, 0, 0, time.UTC)) || ev.ID == "" {
		t.Fatalf("follow: %v %v %+v", err, ok, ev)
	}
	ev, ok, err = parse(evSubType, `{"user_id":"7","user_login":"v","user_name":"V","tier":"2000","is_gift":false}`)
	if err != nil || !ok || ev.Kind != KindSub || ev.Tier != "2" {
		t.Fatalf("sub: %v %v %+v", err, ok, ev)
	}
	// подписка-подарок отдельным событием не приходит
	if _, ok, err := parse(evSubType, `{"user_id":"7","user_login":"v","tier":"1000","is_gift":true}`); err != nil || ok {
		t.Fatalf("gift sub: ok=%v err=%v", ok, err)
	}
	ev, ok, err = parse(evGiftType, `{"user_id":"7","user_login":"v","user_name":"V","tier":"1000","total":5,"is_anonymous":false}`)
	if err != nil || !ok || ev.Kind != KindGift || ev.Count != 5 || ev.Tier != "1" {
		t.Fatalf("gift: %v %v %+v", err, ok, ev)
	}
	ev, ok, err = parse(evGiftType, `{"user_id":"7","user_login":"v","user_name":"V","tier":"1000","total":2,"is_anonymous":true}`)
	if err != nil || !ok || !ev.Anonymous || ev.UserID != "" || ev.Login != "" || ev.Name != "" || ev.Count != 2 {
		t.Fatalf("anon gift: %v %v %+v", err, ok, ev)
	}
	ev, ok, err = parse(evResubType, `{"user_id":"7","user_login":"v","user_name":"V","tier":"3000","cumulative_months":12,"streak_months":4,"message":{"text":"  hi  "}}`)
	if err != nil || !ok || ev.Kind != KindResub || ev.Count != 12 || ev.Streak != 4 || ev.Message != "hi" || ev.Tier != "3" {
		t.Fatalf("resub: %v %v %+v", err, ok, ev)
	}
	ev, ok, err = parse(evResubType, `{"user_id":"7","user_login":"v","tier":"1000","cumulative_months":2,"streak_months":null,"message":{"text":""}}`)
	if err != nil || !ok || ev.Streak != 0 || ev.Message != "" {
		t.Fatalf("resub no streak: %v %v %+v", err, ok, ev)
	}
	ev, ok, err = parse(evCheerType, `{"user_id":"7","user_login":"v","user_name":"V","bits":100,"message":"cheer100 nice","is_anonymous":false}`)
	if err != nil || !ok || ev.Kind != KindCheer || ev.Count != 100 || ev.Message != "cheer100 nice" {
		t.Fatalf("cheer: %v %v %+v", err, ok, ev)
	}
	ev, ok, err = parse(evCheerType, `{"bits":50,"message":"x","is_anonymous":true}`)
	if err != nil || !ok || !ev.Anonymous || ev.Count != 50 {
		t.Fatalf("anon cheer: %v %v %+v", err, ok, ev)
	}
	// рейд: пользователь — канал, откуда пришли
	ev, ok, err = parse(evRaidType, `{"from_broadcaster_user_id":"9","from_broadcaster_user_login":"raider","from_broadcaster_user_name":"Raider","to_broadcaster_user_id":"42","viewers":33}`)
	if err != nil || !ok || ev.Kind != KindRaid || ev.UserID != "9" || ev.Login != "raider" || ev.Count != 33 {
		t.Fatalf("raid: %v %v %+v", err, ok, ev)
	}
	// ошибки
	if _, _, err := parse(evFollowType, `{}`); err == nil {
		t.Fatal("follow без пользователя должен давать ошибку")
	}
	if _, _, err := parse("channel.unknown", `{"user_id":"1"}`); err == nil {
		t.Fatal("неизвестный тип должен давать ошибку")
	}
	if _, _, err := parse(evFollowType, `[]`); err == nil {
		t.Fatal("битый JSON должен давать ошибку")
	}
}

func newChannelHarness(t *testing.T, scopes ...string) (*EventSub, *fakeConn, *helixFake, chan ChannelEvent) {
	t.Helper()
	m, f, _ := newRewardsManager(t, scopes...)
	got := make(chan ChannelEvent, 8)
	es := m.NewChannelEventsSource(func(ev ChannelEvent) { got <- ev }, nil)
	conn := newFakeConn()
	es.UseURL("ws://main")
	es.dialer = func(_ context.Context, url string) (wsConn, error) { return conn, nil }
	return es, conn, f, got
}

func TestChannelEventsSubscribeAndDeliver(t *testing.T) {
	es, conn, f, got := newChannelHarness(t, ScopeReadFollowers, ScopeReadSubs, ScopeReadBits)
	go func() { _, _ = es.session(context.Background()) }()
	conn.in <- welcome("m1", "sess-1", 10)
	waitFor(t, "шесть подписок", func() bool { return f.count() == 6 })
	f.mu.Lock()
	calls := append([]helixCall(nil), f.calls...)
	f.mu.Unlock()
	for _, c := range calls {
		cond := c.Body["condition"].(map[string]any)
		switch c.Body["type"] {
		case evFollowType:
			if c.Body["version"] != "2" || cond["broadcaster_user_id"] != "42" || cond["moderator_user_id"] != "42" {
				t.Fatalf("follow: %+v", c)
			}
		case evRaidType:
			if cond["to_broadcaster_user_id"] != "42" || cond["broadcaster_user_id"] != nil {
				t.Fatalf("raid: %+v", c)
			}
		default:
			if cond["broadcaster_user_id"] != "42" || c.Body["version"] != "1" {
				t.Fatalf("%v: %+v", c.Body["type"], c)
			}
		}
	}
	conn.in <- msgOf("m2", "notification", `{"subscription":{"type":"`+evFollowType+`"},"event":{"user_id":"7","user_login":"viewer","user_name":"Viewer","followed_at":"2026-12-04T11:00:00Z"}}`)
	if ev := <-got; ev.Kind != KindFollow || ev.Login != "viewer" {
		t.Fatalf("%+v", ev)
	}
	conn.Close()
}

func TestChannelEventsSkipUnavailableSubscriptions(t *testing.T) {
	// нет скоупов подписок и битсов (аккаунт ещё не переподключён): остаются фоллоу и рейды
	es, conn, f, _ := newChannelHarness(t, ScopeReadFollowers)
	go func() { _, _ = es.session(context.Background()) }()
	conn.in <- welcome("m1", "sess-1", 10)
	waitFor(t, "две подписки", func() bool { return f.count() == 2 })
	conn.Close()

	// Twitch отвергает подписки (не аффилиат): остальные работают
	es, conn, f, _ = newChannelHarness(t, ScopeReadFollowers, ScopeReadSubs, ScopeReadBits)
	f.reject = map[string]bool{evSubType + "@1": true, evGiftType + "@1": true, evResubType + "@1": true, evCheerType + "@1": true}
	go func() { _, _ = es.session(context.Background()) }()
	conn.in <- welcome("m1", "sess-1", 10)
	waitFor(t, "шесть запросов", func() bool { return f.count() == 6 })
	conn.Close()
}

func TestChannelEventsNothingAccepted(t *testing.T) {
	// скоупов нет, а рейды Twitch отвергает: ни одной подписки — сеанс возвращает причину
	es, conn, f, _ := newChannelHarness(t)
	f.reject = map[string]bool{evRaidType + "@1": true}
	done := make(chan error, 1)
	go func() { _, err := es.session(context.Background()); done <- err }()
	conn.in <- welcome("m1", "sess-1", 10)
	select {
	case err := <-done:
		if !errors.Is(err, ErrNeedScopes) && err == nil {
			t.Fatalf("ожидалась ошибка, получили %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("сеанс не завершился")
	}
}
