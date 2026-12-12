package twitch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestParseAutoMod(t *testing.T) {
	// версия 2, причина automod: category и level внутри automod, позиции включают конец
	ev, err := parseAutoMod(automodHoldType, []byte(`{"user_id":"7","user_login":"viewer","user_name":"Viewer","message_id":"m-1","message":{"text":"damn it"},"reason":"automod","automod":{"category":"profanity","level":2,"boundaries":[{"start_pos":0,"end_pos":3}]},"held_at":"2026-12-02T10:00:00Z"}`))
	if err != nil || ev.Event != "hold" || ev.MessageID != "m-1" || ev.UserID != "7" || ev.Login != "viewer" || ev.Text != "damn it" ||
		ev.Reason != "automod" || ev.Category != "profanity" || ev.Level != 2 || len(ev.Boundaries) != 1 || ev.Boundaries[0] != (AutoModSpan{0, 4}) ||
		!ev.HeldAt.Equal(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("%v %+v", err, ev)
	}
	// версия 2, блокируемое слово
	ev, err = parseAutoMod(automodHoldType, []byte(`{"user_id":"7","message_id":"m-2","message":{"text":"bad word"},"reason":"blocked_term","blocked_term":{"terms_found":[{"boundary":{"start_pos":4,"end_pos":7}}]}}`))
	if err != nil || ev.Reason != "blocked_term" || ev.Category != "" || len(ev.Boundaries) != 1 || ev.Boundaries[0] != (AutoModSpan{4, 8}) {
		t.Fatalf("%v %+v", err, ev)
	}
	// версия 1: category и level на верхнем уровне, причины нет
	ev, err = parseAutoMod(automodHoldType, []byte(`{"user_id":"7","message_id":"m-3","message":{"text":"x"},"category":"aggression","level":3}`))
	if err != nil || ev.Reason != "automod" || ev.Category != "aggression" || ev.Level != 3 || ev.Boundaries == nil || len(ev.Boundaries) != 0 {
		t.Fatalf("%v %+v", err, ev)
	}
	// решение: статус приводится к нижнему регистру
	ev, err = parseAutoMod(automodUpdateType, []byte(`{"user_id":"7","message_id":"m-1","message":{"text":"damn it"},"status":"Approved"}`))
	if err != nil || ev.Event != "update" || ev.Status != AutoModApproved {
		t.Fatalf("%v %+v", err, ev)
	}
	for _, bad := range []string{`{"user_id":"7"}`, `{"message_id":"m"}`, `[]`} {
		if _, err := parseAutoMod(automodHoldType, []byte(bad)); err == nil {
			t.Fatalf("%s: ожидалась ошибка", bad)
		}
	}
}

func TestResolveHeld(t *testing.T) {
	m, f, _ := newRewardsManager(t) // скоупа AutoMod нет
	if err := m.ResolveHeld(context.Background(), "m-1", "7", true); !errors.Is(err, ErrNeedScopes) {
		t.Fatalf("без скоупа: %v", err)
	}
	if f.count() != 0 {
		t.Fatalf("без скоупа запроса быть не должно: %d", f.count())
	}
	m, f, _ = newRewardsManager(t, ScopeManageAutomod)
	if err := m.ResolveHeld(context.Background(), "m-1", "7", true); err != nil {
		t.Fatal(err)
	}
	c := f.last()
	if c.Method != "POST" || c.Path != "/helix/moderation/automod/message" || c.Query != "" || c.Auth != "Bearer tok" ||
		c.Body["user_id"] != "7" || c.Body["msg_id"] != "m-1" || c.Body["action"] != "ALLOW" {
		t.Fatalf("allow: %+v", c)
	}
	if err := m.ResolveHeld(context.Background(), "m-2", "8", false); err != nil {
		t.Fatal(err)
	}
	if c := f.last(); c.Body["action"] != "DENY" || c.Body["msg_id"] != "m-2" {
		t.Fatalf("deny: %+v", c)
	}
}

func hold(msgID, id, text string) string {
	return msgOf(msgID, "notification", `{"subscription":{"type":"`+automodHoldType+`"},"event":{"user_id":"7","user_login":"viewer","user_name":"Viewer","message_id":"`+id+`","message":{"text":"`+text+`"},"reason":"automod","automod":{"category":"profanity","level":2,"boundaries":[{"start_pos":0,"end_pos":3}]},"held_at":"2026-12-02T10:00:00Z"}}`)
}

func newAutoModHarness(t *testing.T, scopes ...string) (*EventSub, *fakeConn, *helixFake, chan AutoModEvent) {
	t.Helper()
	m, f, _ := newRewardsManager(t, scopes...)
	got := make(chan AutoModEvent, 8)
	es := m.NewAutoModSource(func(ev AutoModEvent) { got <- ev }, nil)
	conn := newFakeConn()
	es.UseURL("ws://main")
	es.dialer = func(_ context.Context, url string) (wsConn, error) { return conn, nil }
	return es, conn, f, got
}

func TestAutoModSourceSubscribesAndDelivers(t *testing.T) {
	es, conn, f, got := newAutoModHarness(t, ScopeManageAutomod)
	done := make(chan error, 1)
	go func() { _, err := es.session(context.Background()); done <- err }()
	conn.in <- welcome("m1", "sess-1", 10)
	waitFor(t, "две подписки", func() bool { return f.count() == 2 })
	f.mu.Lock()
	first, second := f.calls[0], f.calls[1]
	f.mu.Unlock()
	for i, c := range []helixCall{first, second} {
		typ := []string{automodHoldType, automodUpdateType}[i]
		cond := c.Body["condition"].(map[string]any)
		if c.Path != "/helix/eventsub/subscriptions" || c.Body["type"] != typ || c.Body["version"] != "2" ||
			cond["broadcaster_user_id"] != "42" || cond["moderator_user_id"] != "42" || c.Query != "" {
			t.Fatalf("подписка %d: %+v", i, c)
		}
	}
	conn.in <- hold("m2", "msg-1", "damn it")
	ev := <-got
	if ev.Event != "hold" || ev.MessageID != "msg-1" || ev.Text != "damn it" || ev.Category != "profanity" {
		t.Fatalf("%+v", ev)
	}
	conn.in <- msgOf("m3", "notification", `{"subscription":{"type":"`+automodUpdateType+`"},"event":{"user_id":"7","message_id":"msg-1","message":{"text":"damn it"},"status":"Denied"}}`)
	if ev := <-got; ev.Event != "update" || ev.Status != AutoModDenied {
		t.Fatalf("update: %+v", ev)
	}
	// награды этот сеанс не принимает: чужой тип уведомления игнорируется
	conn.in <- msgOf("m4", "notification", `{"subscription":{"type":"`+redemptionType+`"},"event":{"id":"r","reward":{"id":"x"}}}`)
	conn.Close()
	if err := <-done; err == nil {
		t.Fatal("обрыв соединения должен вернуть ошибку")
	}
	select {
	case ev := <-got:
		t.Fatalf("лишнее событие: %+v", ev)
	default:
	}
}

func TestAutoModSourceFallsBackToVersion1(t *testing.T) {
	es, conn, f, _ := newAutoModHarness(t, ScopeManageAutomod)
	f.reject = map[string]bool{automodHoldType + "@2": true}
	go func() { _, _ = es.session(context.Background()) }()
	conn.in <- welcome("m1", "sess-1", 10)
	waitFor(t, "три запроса: hold v2 (отказ), hold v1, update v2", func() bool { return f.count() == 3 })
	f.mu.Lock()
	vers := []string{f.calls[0].Body["version"].(string), f.calls[1].Body["version"].(string), f.calls[2].Body["version"].(string)}
	types := []any{f.calls[1].Body["type"], f.calls[2].Body["type"]}
	f.mu.Unlock()
	if vers[0] != "2" || vers[1] != "1" || vers[2] != "2" || types[0] != automodHoldType || types[1] != automodUpdateType {
		t.Fatalf("версии %v, типы %v", vers, types)
	}
	conn.Close()
}

func TestAutoModSourceNeedsScope(t *testing.T) {
	es, _, f, _ := newAutoModHarness(t) // только скоупы наград
	dialed := false
	es.dialer = func(context.Context, string) (wsConn, error) { dialed = true; return newFakeConn(), nil }
	if _, err := es.session(context.Background()); !errors.Is(err, ErrNeedScopes) {
		t.Fatalf("ожидался ErrNeedScopes, получили %v", err)
	}
	if dialed || f.count() != 0 {
		t.Fatalf("без скоупа сокет не открывается и не подписывается: dialed=%v запросов=%d", dialed, f.count())
	}
}
