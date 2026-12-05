package wasmplugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHandleRoutesAndResponses(t *testing.T) {
	meta := baseMeta("greeter")
	meta.Routes = []Route{{"GET", "/greet", "greet"}, {"POST", "/empty", "empty"}, {"GET", "/bad", "bad"}, {"GET", "/st", "st"}}
	mod := &fakeModule{meta: meta, handler: func(in *fakeInst, name string, arg []byte) ([]byte, error) {
		switch name {
		case "greet":
			var r Request
			_ = json.Unmarshal(arg, &r)
			return []byte(`{"body":{"hello":"` + r.Query["name"] + `"}}`), nil
		case "empty":
			return nil, nil
		case "st":
			return []byte(`{"status":999,"body":1}`), nil
		}
		return []byte(`not json`), nil
	}}
	p := newTestPlugin(t, mod, Services{})
	ctx := context.Background()

	res, err := p.Handle(ctx, Request{Method: "GET", Path: "/greet", Query: map[string]string{"name": "oc"}})
	if err != nil || res.Status != 200 || string(res.Body) != `{"hello":"oc"}` {
		t.Fatalf("greet: %v %+v", err, res)
	}
	if res, err = p.Handle(ctx, Request{Method: "POST", Path: "/empty"}); err != nil || res.Status != 204 {
		t.Fatalf("empty: %v %+v", err, res)
	}
	// sad path
	if _, err = p.Handle(ctx, Request{Method: "POST", Path: "/greet"}); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("wrong method must be ErrNoRoute, got %v", err)
	}
	if _, err = p.Handle(ctx, Request{Method: "GET", Path: "/bad"}); err == nil {
		t.Fatal("invalid JSON from plugin must be an error")
	}
	if _, err = p.Handle(ctx, Request{Method: "GET", Path: "/st"}); err == nil {
		t.Fatal("status 999 must be rejected")
	}
	if p.Info().State != StateRunning {
		t.Fatal("a bad response is not a crash")
	}
}

func TestCrashRestartKeepsStorageAndLoopGuard(t *testing.T) {
	meta := baseMeta("crashy")
	meta.Permissions = []string{PermStorage}
	meta.Routes = []Route{{"GET", "/inc", "inc"}, {"GET", "/boom", "boom"}}
	store := &memStorage{}
	mod := &fakeModule{meta: meta, handler: func(in *fakeInst, name string, arg []byte) ([]byte, error) {
		if name == "boom" {
			return nil, errors.New("wasm trap: unreachable")
		}
		cur := in.hc("storage.get", map[string]string{"key": "n"})
		n, _ := cur["value"].(float64)
		in.hc("storage.set", map[string]any{"key": "n", "value": n + 1})
		return []byte(`{"body":{"n":` + strings.TrimSuffix(strings.TrimSuffix(jsonNum(n+1), ".0"), "") + `}}`), nil
	}}
	p := newTestPlugin(t, mod, Services{Storage: store}, PermStorage)
	ctx := context.Background()
	inc := func() string {
		r, err := p.Handle(ctx, Request{Method: "GET", Path: "/inc"})
		if err != nil {
			t.Fatal(err)
		}
		return string(r.Body)
	}
	inc()
	if got := inc(); got != `{"n":2}` {
		t.Fatalf("counter = %s", got)
	}
	if _, err := p.Handle(ctx, Request{Method: "GET", Path: "/boom"}); err == nil {
		t.Fatal("trap must surface as an error")
	}
	if mod.count() != 2 {
		t.Fatalf("instance must be recreated after a trap, instances=%d", mod.count())
	}
	if got := inc(); got != `{"n":3}` {
		t.Fatalf("state must survive the restart, got %s", got)
	}
	if p.Info().Restarts != 1 {
		t.Fatalf("restarts = %d", p.Info().Restarts)
	}
	// sad path: падает снова и снова → failed, дальше маршруты недоступны
	for i := 0; i < crashLimit; i++ {
		_, _ = p.Handle(ctx, Request{Method: "GET", Path: "/boom"})
	}
	if st := p.Info(); st.State != StateFailed || st.LastError == "" {
		t.Fatalf("crash loop must end in failed with a reason: %+v", st)
	}
	if _, err := p.Handle(ctx, Request{Method: "GET", Path: "/inc"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("failed plugin must be unavailable, got %v", err)
	}
	if err := p.ResetFailure(); err != nil || p.Info().State != StateRunning {
		t.Fatalf("manual restart must recover: %v %+v", err, p.Info())
	}
}

func jsonNum(f float64) string { b, _ := json.Marshal(f); return string(b) }

func TestPermissionsDenyUntilGranted(t *testing.T) {
	meta := baseMeta("perm")
	meta.Permissions = []string{PermStorage, PermTimer}
	var denied, allowed atomic.Value
	mod := &fakeModule{meta: meta, handler: func(in *fakeInst, name string, arg []byte) ([]byte, error) {
		r := in.hc("storage.set", map[string]any{"key": "k", "value": 1})
		if name == "first" {
			denied.Store(r)
		} else {
			allowed.Store(r)
		}
		return nil, nil
	}}
	meta.Routes = []Route{{"GET", "/first", "first"}, {"GET", "/second", "second"}}
	mod.meta = meta
	store := &memStorage{}
	p := newTestPlugin(t, mod, Services{Storage: store})
	ctx := context.Background()
	_, _ = p.Handle(ctx, Request{Method: "GET", Path: "/first"})
	if r, _ := denied.Load().(map[string]any); r == nil || !strings.Contains(r["error"].(string), "permission denied") {
		t.Fatalf("storage without grant must be denied: %v", r)
	}
	if _, ok, _ := store.Get(ctx, "perm", "k"); ok {
		t.Fatal("denied write must not reach the storage")
	}
	p.setGrants([]string{PermStorage, PermNetHTTP}) // net.http не запрашивался — отфильтруется
	if p.granted(PermNetHTTP) {
		t.Fatal("a permission the plugin did not request must not be grantable")
	}
	_, _ = p.Handle(ctx, Request{Method: "GET", Path: "/second"})
	if r, _ := allowed.Load().(map[string]any); r == nil || r["error"] != nil {
		t.Fatalf("granted storage must work: %v", r)
	}
	if _, ok, _ := store.Get(ctx, "perm", "k"); !ok {
		t.Fatal("write must reach the storage")
	}
}

func TestEventsRedemptionAndTimer(t *testing.T) {
	meta := baseMeta("ev")
	meta.Permissions = []string{PermRedeem, PermTimer}
	meta.Subscriptions = []string{EventRedemption}
	var mu sync.Mutex
	var got []string
	mod := &fakeModule{meta: meta, handler: func(in *fakeInst, name string, arg []byte) ([]byte, error) {
		var ev struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		_ = json.Unmarshal(arg, &ev)
		mu.Lock()
		got = append(got, ev.Type+":"+string(ev.Data))
		mu.Unlock()
		if ev.Type == EventRedemption {
			in.hc("timer.set", map[string]any{"id": "t", "ms": minTimerMS})
		}
		return nil, nil
	}}
	p := newTestPlugin(t, mod, Services{})
	if p.Deliver(EventRedemption, map[string]string{"id": "1"}) {
		t.Fatal("without the grant the redemption must not be delivered")
	}
	p.setGrants([]string{PermRedeem, PermTimer})
	if !p.Deliver(EventRedemption, map[string]string{"id": "2"}) {
		t.Fatal("granted and subscribed: must be delivered")
	}
	waitFor(t, "redemption and timer events", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) >= 2 })
	mu.Lock()
	defer mu.Unlock()
	if got[0] != `twitch.redemption:{"id":"2"}` || got[1] != `timer:{"id":"t"}` {
		t.Fatalf("events: %v", got)
	}
	// sad path: чужое событие, на которое подписки нет
	other := baseMeta("other")
	omod := &fakeModule{meta: other, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	op := newTestPlugin(t, omod, Services{})
	if op.Deliver("something.else", 1) {
		t.Fatal("an unknown event must not be delivered")
	}
}

func TestTimerRulesAndReplace(t *testing.T) {
	meta := baseMeta("tm")
	meta.Permissions = []string{PermTimer}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	p := newTestPlugin(t, mod, Services{}, PermTimer)
	call := func(arg any) map[string]any {
		b, _ := json.Marshal(arg)
		var m map[string]any
		_ = json.Unmarshal(p.hostCall(context.Background(), "timer.set", b), &m)
		return m
	}
	if r := call(map[string]any{"id": "a", "ms": 1}); r["error"] == nil {
		t.Fatal("too short timer must be rejected")
	}
	if r := call(map[string]any{"id": "", "ms": 100}); r["error"] == nil {
		t.Fatal("empty id must be rejected")
	}
	for i := 0; i < maxTimers; i++ {
		if r := call(map[string]any{"id": "t" + string(rune('a'+i)), "ms": 100000}); r["error"] != nil {
			t.Fatalf("timer %d: %v", i, r)
		}
	}
	if r := call(map[string]any{"id": "extra", "ms": 100000}); r["error"] == nil {
		t.Fatal("the timer limit must be enforced")
	}
	if r := call(map[string]any{"id": "ta", "ms": 200000}); r["error"] != nil {
		t.Fatal("replacing a timer by id must not count against the limit")
	}
	p.hostCall(context.Background(), "timer.clear", []byte(`{"id":"ta"}`))
	if r := call(map[string]any{"id": "extra", "ms": 100000}); r["error"] != nil {
		t.Fatalf("clear must free a slot: %v", r)
	}
}

func TestFetchEventAndLocalNetworkBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pong " + r.Method))
	}))
	defer srv.Close()

	run := func(client *http.Client) fetchResult {
		meta := baseMeta("fetcher")
		meta.Permissions = []string{PermNetHTTP}
		meta.Subscriptions = nil
		meta.Routes = []Route{{"GET", "/go", "go"}}
		resCh := make(chan fetchResult, 1)
		mod := &fakeModule{meta: meta, handler: func(in *fakeInst, name string, arg []byte) ([]byte, error) {
			if name == "go" {
				if r := in.hc("http.fetch", map[string]any{"id": "r1", "url": srv.URL}); r["error"] != nil {
					t.Errorf("fetch rejected: %v", r)
				}
				return nil, nil
			}
			var ev struct {
				Type string      `json:"type"`
				Data fetchResult `json:"data"`
			}
			_ = json.Unmarshal(arg, &ev)
			if ev.Type == EventHTTPResponse {
				resCh <- ev.Data
			}
			return nil, nil
		}}
		p := newTestPlugin(t, mod, Services{Fetch: client}, PermNetHTTP)
		if _, err := p.Handle(context.Background(), Request{Method: "GET", Path: "/go"}); err != nil {
			t.Fatal(err)
		}
		return <-resCh
	}
	if r := run(newFetchClient(true)); r.Status != 200 || r.Body != "pong GET" || r.ID != "r1" {
		t.Fatalf("local fetch (allowed in this test): %+v", r)
	}
	// sad path: продовый клиент не пускает в loopback, и это приходит событием с error
	if r := run(newFetchClient(false)); r.Error == "" || r.Status != 0 {
		t.Fatalf("loopback must be blocked by the dialer: %+v", r)
	}
}

func TestFetchValidateAndBlockedAddr(t *testing.T) {
	for _, a := range []fetchArgs{
		{ID: "", URL: "https://example.com"},
		{ID: "x", URL: "file:///etc/passwd"},
		{ID: "x", URL: "ftp://example.com"},
		{ID: "x", URL: "http://"},
		{ID: "x", Method: "TRACE", URL: "https://example.com"},
		{ID: "x", URL: "https://example.com", Body: strings.Repeat("a", fetchMaxReq+1)},
	} {
		if a.validate() == nil {
			t.Errorf("must be rejected: %+v", a)
		}
	}
	ok := fetchArgs{ID: "x", Method: "post", URL: "https://example.com"}
	if err := ok.validate(); err != nil || ok.Method != "POST" {
		t.Fatalf("valid args: %v %+v", err, ok)
	}
	for ip, blocked := range map[string]bool{
		"127.0.0.1": true, "::1": true, "10.1.2.3": true, "192.168.0.5": true, "172.16.0.1": true,
		"169.254.169.254": true, "100.64.0.1": true, "0.0.0.0": true, "224.0.0.1": true, "::ffff:127.0.0.1": true,
		"fe80::1": true, "fc00::1": true,
		"8.8.8.8": false, "1.1.1.1": false, "2606:4700:4700::1111": false,
	} {
		err := publicOnly("tcp", ip+":80", nil)
		if ip == "::1" || strings.Contains(ip, ":") && !strings.HasPrefix(ip, "::ffff") {
			err = publicOnly("tcp", "["+ip+"]:80", nil)
		}
		if (err != nil) != blocked {
			t.Errorf("%s: blocked=%v, err=%v", ip, blocked, err)
		}
	}
}

func TestFetchInflightLimit(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	meta := baseMeta("limit")
	meta.Permissions = []string{PermNetHTTP}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	p := newTestPlugin(t, mod, Services{Fetch: newFetchClient(true)}, PermNetHTTP)
	var last map[string]any
	for i := 0; i <= fetchMaxInfly; i++ {
		b, _ := json.Marshal(map[string]any{"id": "r" + string(rune('a'+i)), "url": srv.URL})
		last = nil
		_ = json.Unmarshal(p.hostCall(context.Background(), "http.fetch", b), &last)
		if i < fetchMaxInfly && last["error"] != nil {
			t.Fatalf("request %d rejected: %v", i, last)
		}
	}
	if last["error"] == nil {
		t.Fatal("request over the in-flight limit must be rejected")
	}
}

func TestRedeemOp(t *testing.T) {
	meta := baseMeta("rd")
	meta.Permissions = []string{PermRedeem}
	meta.Subscriptions = []string{EventRedemption}
	var calls []string
	var mu sync.Mutex
	svc := Services{Redeem: func(_ context.Context, rw, id, st string) error {
		mu.Lock()
		calls = append(calls, rw+"/"+id+"/"+st)
		mu.Unlock()
		if id == "fail" {
			return errors.New("helix: 400")
		}
		return nil
	}}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	p := newTestPlugin(t, mod, svc, PermRedeem)
	do := func(a map[string]string) map[string]any {
		b, _ := json.Marshal(a)
		var m map[string]any
		_ = json.Unmarshal(p.hostCall(context.Background(), "twitch.redemption.update", b), &m)
		return m
	}
	if r := do(map[string]string{"rewardId": "rw", "id": "r1", "status": "FULFILLED"}); r["error"] != nil {
		t.Fatal(r)
	}
	// sad path
	if r := do(map[string]string{"rewardId": "rw", "id": "r1", "status": "UNFULFILLED"}); r["error"] == nil {
		t.Fatal("only FULFILLED/CANCELED are allowed")
	}
	if r := do(map[string]string{"rewardId": "", "id": "r1", "status": "FULFILLED"}); r["error"] == nil {
		t.Fatal("rewardId is required")
	}
	if r := do(map[string]string{"rewardId": "rw", "id": "fail", "status": "CANCELED"}); r["error"] != "helix: 400" {
		t.Fatalf("host error must reach the plugin: %v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != "rw/r1/FULFILLED" {
		t.Fatalf("calls: %v", calls)
	}
}

func TestUnknownOpAndLog(t *testing.T) {
	mod := &fakeModule{meta: baseMeta("misc"), handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	p := newTestPlugin(t, mod, Services{})
	var m map[string]any
	_ = json.Unmarshal(p.hostCall(context.Background(), "rm.rf", nil), &m)
	if m["error"] == nil {
		t.Fatal("unknown op must be an error")
	}
	if out := p.hostCall(context.Background(), "log", []byte(`{"level":"warn","msg":"hi","fields":{"a":1}}`)); out != nil {
		t.Fatalf("log returns nothing, got %s", out)
	}
	lw := &lineWriter{log: quietLog()}
	if n, err := lw.Write([]byte("panic: x\ngoroutine 1")); err != nil || n != 20 {
		t.Fatalf("lineWriter: %d %v", n, err)
	}
}

type fakeBus struct {
	mu        sync.Mutex
	declared  map[string][]string
	forgotten []string
	pub       []string
	err       error
}

func (b *fakeBus) Declare(plugin string, topics []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.declared == nil {
		b.declared = map[string][]string{}
	}
	b.declared[plugin] = topics
	return nil
}
func (b *fakeBus) Forget(plugin string) {
	b.mu.Lock()
	b.forgotten = append(b.forgotten, plugin)
	b.mu.Unlock()
}
func (b *fakeBus) Publish(plugin, topic string, data json.RawMessage, retain bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.pub = append(b.pub, fmt.Sprintf("%s/%s/%s/%v", plugin, topic, data, retain))
	return nil
}

func TestEventsPublishNeedsPermissionAndUsesHostNamespace(t *testing.T) {
	bus := &fakeBus{}
	meta := baseMeta("music")
	meta.Events = []EventDecl{{ID: "now"}}
	meta.Permissions = []string{PermPublish} // выдать можно только то, что плагин запросил
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	denied := newTestPlugin(t, mod, Services{Events: bus})
	var m map[string]any
	_ = json.Unmarshal(denied.hostCall(context.Background(), "events.publish", []byte(`{"topic":"now","data":1}`)), &m)
	if m["error"] == nil || len(bus.pub) != 0 {
		t.Fatalf("без права публикация должна отклоняться: %v %v", m, bus.pub)
	}
	p := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, Services{Events: bus}, PermPublish)
	// плагин не может указать чужое пространство имён: plugin в аргументе игнорируется
	out := p.hostCall(context.Background(), "events.publish", []byte(`{"plugin":"evil","topic":"now","data":{"a":1},"retain":true}`))
	if string(out) != "{}" || len(bus.pub) != 1 || bus.pub[0] != `music/now/{"a":1}/true` {
		t.Fatalf("out=%s pub=%v", out, bus.pub)
	}
	bus.err = errors.New("topic is not declared by the plugin")
	m = nil
	_ = json.Unmarshal(p.hostCall(context.Background(), "events.publish", []byte(`{"topic":"other","data":1}`)), &m)
	if m["error"] != "topic is not declared by the plugin" {
		t.Fatalf("ошибка брокера должна дойти до плагина: %v", m)
	}
	if got := bus.declared["music"]; len(got) != 1 || got[0] != "now" {
		t.Fatalf("topics: %v", bus.declared)
	}
}

func TestEventsUnavailableWithoutBusAndForgetOnStop(t *testing.T) {
	a := baseMeta("a")
	a.Permissions = []string{PermPublish}
	mod := &fakeModule{meta: a, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	p := newTestPlugin(t, mod, Services{}, PermPublish)
	var m map[string]any
	_ = json.Unmarshal(p.hostCall(context.Background(), "events.publish", []byte(`{"topic":"x","data":1}`)), &m)
	if m["error"] == nil {
		t.Fatal("без брокера публикация недоступна")
	}
	bus := &fakeBus{}
	p2 := newTestPlugin(t, &fakeModule{meta: baseMeta("b"), handler: mod.handler}, Services{Events: bus})
	p2.Stop()
	if len(bus.forgotten) != 1 || bus.forgotten[0] != "b" {
		t.Fatalf("Stop должен снимать топики: %v", bus.forgotten)
	}
}

func TestChatSendNeedsPermissionAndIsLimited(t *testing.T) {
	meta := baseMeta("music")
	meta.Permissions = []string{PermChat}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	sent := make(chan string, 10)
	svc := Services{Say: func(_ context.Context, text, replyTo string, asStreamer bool) error {
		if asStreamer {
			text += "@streamer"
		}
		sent <- text + "|" + replyTo
		return nil
	}}

	denied := newTestPlugin(t, mod, svc)
	var m map[string]any
	_ = json.Unmarshal(denied.hostCall(context.Background(), "chat.send", []byte(`{"text":"hi"}`)), &m)
	if m["error"] == nil || len(sent) != 0 {
		t.Fatalf("без права сообщение не уходит: %v", m)
	}

	p := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, svc, PermChat)
	if out := p.hostCall(context.Background(), "chat.send", []byte(`{"text":"  привет  ","channel":"evil"}`)); string(out) != "{}" {
		t.Fatalf("out=%s", out)
	}
	select {
	case got := <-sent:
		if got != "привет|" { // канал плагин выбрать не может: хост его не читает; без as — бот
			t.Fatalf("got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("сообщение не отправлено")
	}
	// от имени стримера нужно своё право: chat.send его не заменяет, а чужое значение as отклоняется
	m = nil
	_ = json.Unmarshal(p.hostCall(context.Background(), "chat.send", []byte(`{"text":"я","as":"streamer"}`)), &m)
	if m["error"] == nil || len(sent) != 0 {
		t.Fatalf("без chat.sendAsStreamer писать от стримера нельзя: %v", m)
	}
	m = nil
	_ = json.Unmarshal(p.hostCall(context.Background(), "chat.send", []byte(`{"text":"я","as":"bot"}`)), &m)
	if m["error"] == nil || len(sent) != 0 {
		t.Fatalf("неизвестное as отклоняется: %v", m)
	}
	metaAs := meta // право учитывается, только если плагин его запросил в мете
	metaAs.Permissions = []string{PermChatAsStreamer}
	ps := newTestPlugin(t, &fakeModule{meta: metaAs, handler: mod.handler}, svc, PermChatAsStreamer)
	if out := ps.hostCall(context.Background(), "chat.send", []byte(`{"text":"я","as":"streamer"}`)); string(out) != "{}" {
		t.Fatalf("out=%s", out)
	}
	select {
	case got := <-sent:
		if got != "я@streamer|" {
			t.Fatalf("got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("сообщение от стримера не отправлено")
	}
	m = nil
	_ = json.Unmarshal(ps.hostCall(context.Background(), "chat.send", []byte(`{"text":"бот"}`)), &m)
	if m["error"] == nil {
		t.Fatalf("право chat.sendAsStreamer не даёт писать от бота: %v", m)
	}
	// ответ реплаем: id сообщения передаётся хосту, мусор вместо id отклоняется
	if out := p.hostCall(context.Background(), "chat.send", []byte(`{"text":"ответ","replyTo":"abc-123"}`)); string(out) != "{}" {
		t.Fatalf("out=%s", out)
	}
	select {
	case got := <-sent:
		if got != "ответ|abc-123" {
			t.Fatalf("got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ответ не отправлен")
	}
	// плохой текст
	for _, a := range []string{`{"text":"x","replyTo":"a b"}`, `{"text":"x","replyTo":"` + strings.Repeat("a", 65) + `"}`, `{"text":""}`, `{"text":"   "}`, `{"text":"` + strings.Repeat("я", chatMaxText+1) + `"}`, `{"text":1}`, `nope`} {
		m = nil
		_ = json.Unmarshal(p.hostCall(context.Background(), "chat.send", []byte(a)), &m)
		if m["error"] == nil {
			t.Fatalf("%.30s должно отклоняться", a)
		}
	}
	// всплеск: chatBurst сообщений проходят (два уже ушли), следующее отклоняется
	ok, limited := 2, 0 // два сообщения уже ушли (обычное и реплай)
	for i := 0; i < chatBurst+2; i++ {
		m = nil
		_ = json.Unmarshal(p.hostCall(context.Background(), "chat.send", []byte(`{"text":"x"}`)), &m)
		if m["error"] == nil {
			ok++
		} else if m["error"] == "rate limit exceeded" {
			limited++
		}
	}
	if ok != chatBurst || limited != 4 { // из chatBurst+2 попыток проходит одна: два токена уже потрачены
		t.Fatalf("ok=%d limited=%d", ok, limited)
	}
}

func TestChatSendUnavailableWithoutService(t *testing.T) {
	meta := baseMeta("a")
	meta.Permissions = []string{PermChat}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	p := newTestPlugin(t, mod, Services{}, PermChat)
	var m map[string]any
	_ = json.Unmarshal(p.hostCall(context.Background(), "chat.send", []byte(`{"text":"hi"}`)), &m)
	if m["error"] == nil {
		t.Fatal("без сервиса чата операция недоступна")
	}
}

func TestChatModerate(t *testing.T) {
	meta := baseMeta("mod")
	meta.Permissions = []string{PermChatModerate}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	var got []ModerateAction
	svc := Services{Moderate: func(_ context.Context, a ModerateAction) error { got = append(got, a); return nil }}
	call := func(p *Plugin, op, arg string) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(p.hostCall(context.Background(), op, []byte(arg)), &m)
		return m
	}

	// без выданного права ничего не выполняется
	denied := newTestPlugin(t, mod, svc)
	if m := call(denied, "chat.ban", `{"userId":"1"}`); m["error"] == nil || len(got) != 0 {
		t.Fatalf("без права бан не проходит: %v", m)
	}

	p := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, svc, PermChatModerate)
	if m := call(p, "chat.delete", `{"messageId":"abc-123","channel":"evil"}`); m["error"] != nil {
		t.Fatalf("delete: %v", m)
	}
	if m := call(p, "chat.timeout", `{"userId":"42","seconds":600,"reason":"spam"}`); m["error"] != nil {
		t.Fatalf("timeout: %v", m)
	}
	if m := call(p, "chat.ban", `{"userId":"42"}`); m["error"] != nil {
		t.Fatalf("ban: %v", m)
	}
	want := []ModerateAction{{Op: "delete", MessageID: "abc-123"}, {Op: "timeout", UserID: "42", Seconds: 600, Reason: "spam"}, {Op: "ban", UserID: "42"}}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("got %+v", got)
	}

	// неверные аргументы не доходят до хоста (и не тратят лимит: проверка идёт до лимитера)
	got = nil
	for op, args := range map[string][]string{
		"chat.delete":  {`{}`, `{"messageId":"a b"}`, `{"messageId":"` + strings.Repeat("a", 65) + `"}`},
		"chat.timeout": {`{"userId":"1"}`, `{"userId":"1","seconds":0}`, `{"userId":"1","seconds":1209601}`, `{"userId":"x y","seconds":60}`, `{"userId":"1","seconds":60,"reason":"` + strings.Repeat("я", 501) + `"}`},
		"chat.ban":     {`{}`, `{"userId":"../1"}`, `nope`},
	} {
		for _, a := range args {
			if m := call(p, op, a); m["error"] == nil {
				t.Fatalf("%s %.30s должно отклоняться", op, a)
			}
		}
	}
	if len(got) != 0 {
		t.Fatalf("неверные запросы дошли до хоста: %+v", got)
	}
}

type fakeChannel struct {
	info    ChannelInfo
	updates []string
	queries []string
	fail    error
}

func (f *fakeChannel) Info(context.Context) (ChannelInfo, error) { return f.info, f.fail }
func (f *fakeChannel) Update(_ context.Context, title, gameID *string) error {
	t, g := "-", "-"
	if title != nil {
		t = *title
	}
	if gameID != nil {
		g = *gameID
	}
	f.updates = append(f.updates, t+"|"+g)
	return f.fail
}
func (f *fakeChannel) Search(_ context.Context, q string, first int) ([]Category, error) {
	f.queries = append(f.queries, q)
	if f.fail != nil {
		return nil, f.fail
	}
	if q == "none" {
		return nil, nil
	}
	return []Category{{ID: "490", Name: "Dark Souls III"}}, nil
}
func (f *fakeChannel) Top(context.Context) ([]Category, error) {
	return []Category{{ID: "1", Name: "Just Chatting"}, {ID: "2", Name: "Minecraft"}, {ID: "3", Name: "Chess"}}, nil
}

func TestChannelOps(t *testing.T) {
	meta := baseMeta("chan")
	meta.Permissions = []string{PermChannel}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	fc := &fakeChannel{info: ChannelInfo{Title: "Speedrun", GameID: "490", GameName: "Dark Souls III"}}
	svc := Services{Channel: fc}
	call := func(p *Plugin, op, arg string) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(p.hostCall(context.Background(), op, []byte(arg)), &m)
		return m
	}

	denied := newTestPlugin(t, mod, svc)
	if m := call(denied, "channel.get", `{}`); m["error"] == nil {
		t.Fatalf("без права канал недоступен: %v", m)
	}

	p := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, svc, PermChannel)
	if m := call(p, "channel.get", ``); m["title"] != "Speedrun" || m["gameId"] != "490" || m["gameName"] != "Dark Souls III" {
		t.Fatalf("get: %v", m)
	}
	if m := call(p, "channel.update", `{"title":"New","gameId":"0"}`); m["error"] != nil || len(fc.updates) != 1 || fc.updates[0] != "New|0" {
		t.Fatalf("update: %v %v", m, fc.updates)
	}
	if call(p, "channel.update", `{"gameId":"9"}`); fc.updates[1] != "-|9" {
		t.Fatalf("название не должно меняться, если не передано: %v", fc.updates)
	}
	m := call(p, "channel.categories", `{"query":"dark","first":5}`)
	cs, _ := m["categories"].([]any)
	if len(cs) != 1 || fc.queries[0] != "dark" {
		t.Fatalf("categories: %v %v", m, fc.queries)
	}
	if m := call(p, "channel.categories", `{"query":"none"}`); m["categories"] == nil {
		t.Fatalf("пустой результат — [], а не null: %v", m)
	}
	m = call(p, "channel.topCategories", `{"first":2}`)
	if cs, _ := m["categories"].([]any); len(cs) != 2 {
		t.Fatalf("top first=2: %v", m)
	}
	if m := call(p, "channel.topCategories", `{"first":101}`); m["error"] == nil {
		t.Fatalf("first > 100 должно отклоняться: %v", m)
	}
	if m := call(p, "channel.categories", `nope`); m["error"] == nil {
		t.Fatalf("битые аргументы: %v", m)
	}

	// ошибка Twitch доходит до плагина как есть
	fc.fail = errors.New("connect it again")
	p2 := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, svc, PermChannel)
	if m := call(p2, "channel.update", `{"title":"x"}`); m["error"] != "connect it again" {
		t.Fatalf("%v", m)
	}
	// без сервиса
	p3 := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, Services{}, PermChannel)
	if m := call(p3, "channel.get", `{}`); m["error"] == nil {
		t.Fatalf("без сервиса: %v", m)
	}
}

func TestChannelLimits(t *testing.T) {
	meta := baseMeta("chan")
	meta.Permissions = []string{PermChannel}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	fc := &fakeChannel{}
	p := newTestPlugin(t, mod, Services{Channel: fc}, PermChannel)
	run := func(op, arg string) string {
		var m map[string]any
		_ = json.Unmarshal(p.hostCall(context.Background(), op, []byte(arg)), &m)
		s, _ := m["error"].(string)
		return s
	}
	for i := 0; i < searchBurst+2; i++ {
		got := run("channel.categories", `{"query":"dark"}`)
		if (i >= searchBurst) != (got == "rate limit exceeded") {
			t.Fatalf("поиск %d: %q", i, got)
		}
	}
	if len(fc.queries) != searchBurst {
		t.Fatalf("до Twitch дошло %d поисков, ожидалось %d", len(fc.queries), searchBurst)
	}
	for i := 0; i < updateBurst+1; i++ {
		got := run("channel.update", `{"title":"x"}`)
		if (i >= updateBurst) != (got == "rate limit exceeded") {
			t.Fatalf("изменение %d: %q", i, got)
		}
	}
	// лимиты независимы: изменение не съело поиск, чтение не ограничено
	if got := run("channel.get", `{}`); got != "" {
		t.Fatalf("get: %q", got)
	}
}

func TestChatAutoMod(t *testing.T) {
	meta := baseMeta("mod")
	meta.Permissions = []string{PermChatAutoMod}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	var got []ModerateAction
	svc := Services{Moderate: func(_ context.Context, a ModerateAction) error { got = append(got, a); return nil }}
	call := func(p *Plugin, arg string) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(p.hostCall(context.Background(), "chat.automod", []byte(arg)), &m)
		return m
	}

	// без выданного права ничего не выполняется; право chat.moderate его не заменяет
	denied := newTestPlugin(t, mod, svc, PermChatModerate)
	if m := call(denied, `{"messageId":"m1","userId":"7","action":"allow"}`); m["error"] == nil || len(got) != 0 {
		t.Fatalf("без права chat.automod решение не проходит: %v", m)
	}

	p := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, svc, PermChatAutoMod)
	if m := call(p, `{"messageId":"abc-123","userId":"42","action":"allow","channel":"evil"}`); m["error"] != nil {
		t.Fatalf("allow: %v", m)
	}
	if m := call(p, `{"messageId":"abc-124","userId":"42","action":"deny"}`); m["error"] != nil {
		t.Fatalf("deny: %v", m)
	}
	want := []ModerateAction{{Op: "automod.allow", MessageID: "abc-123", UserID: "42"}, {Op: "automod.deny", MessageID: "abc-124", UserID: "42"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v", got)
	}

	// неверные аргументы до хоста не доходят
	got = nil
	for _, a := range []string{`{}`, `nope`, `{"messageId":"m1","userId":"7"}`, `{"messageId":"m1","userId":"7","action":"maybe"}`,
		`{"messageId":"a b","userId":"7","action":"allow"}`, `{"messageId":"m1","userId":"../7","action":"allow"}`, `{"userId":"7","action":"allow"}`} {
		if m := call(p, a); m["error"] == nil {
			t.Fatalf("%.40s должно отклоняться", a)
		}
	}
	if len(got) != 0 {
		t.Fatalf("до хоста дошло лишнее: %+v", got)
	}

	// без сервиса (нет Twitch) — ошибка, а не паника
	nosvc := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, Services{}, PermChatAutoMod)
	if m := call(nosvc, `{"messageId":"m1","userId":"7","action":"allow"}`); m["error"] == nil {
		t.Fatal("без сервиса решение недоступно")
	}
}

func TestDeliverTwitchEvents(t *testing.T) {
	meta := baseMeta("ev")
	meta.Permissions = []string{PermTwitchEvents}
	meta.Subscriptions = []string{EventTwitchEvents}
	var mu sync.Mutex
	var got []string
	mod := &fakeModule{meta: meta, handler: func(_ *fakeInst, _ string, arg []byte) ([]byte, error) {
		mu.Lock()
		got = append(got, string(arg))
		mu.Unlock()
		return nil, nil
	}}
	p := newTestPlugin(t, mod, Services{})
	ev := map[string]any{"kind": "follow", "id": "f1", "login": "viewer"}
	if p.Deliver(EventTwitchEvents, ev) {
		t.Fatal("без разрешения twitch.events событие не доставляется")
	}
	p.setGrants([]string{PermTwitchEvents})
	if !p.Deliver(EventTwitchEvents, ev) {
		t.Fatal("подписка и разрешение есть: событие должно быть доставлено")
	}
	waitFor(t, "twitch event", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got[0], `"type":"twitch.events"`) || !strings.Contains(got[0], `"login":"viewer"`) {
		t.Fatalf("событие: %s", got[0])
	}
}

func TestDeliverAutoMod(t *testing.T) {
	meta := baseMeta("mod")
	meta.Permissions = []string{PermChatAutoMod}
	meta.Subscriptions = []string{EventAutoMod}
	var mu sync.Mutex
	var got []string
	mod := &fakeModule{meta: meta, handler: func(_ *fakeInst, _ string, arg []byte) ([]byte, error) {
		mu.Lock()
		got = append(got, string(arg))
		mu.Unlock()
		return nil, nil
	}}
	p := newTestPlugin(t, mod, Services{})
	ev := map[string]any{"event": "hold", "messageId": "m1", "userId": "7", "text": "damn it"}
	if p.Deliver(EventAutoMod, ev) {
		t.Fatal("без разрешения chat.automod событие не доставляется")
	}
	p.setGrants([]string{PermChatAutoMod})
	if !p.Deliver(EventAutoMod, ev) {
		t.Fatal("подписка и разрешение есть: событие должно быть доставлено")
	}
	waitFor(t, "automod event", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got[0], `"type":"chat.automod"`) || !strings.Contains(got[0], `"text":"damn it"`) {
		t.Fatalf("событие: %s", got[0])
	}
	// задержанные сообщения не приходят как обычный чат: общий чат им не канал
	if p.DeliverChat(ev) {
		t.Fatal("DeliverChat не должен принимать сообщения AutoMod: подписки chat.message нет")
	}
}

func TestChatModerateIsLimited(t *testing.T) {
	meta := baseMeta("mod")
	meta.Permissions = []string{PermChatModerate}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	n := 0
	p := newTestPlugin(t, mod, Services{Moderate: func(context.Context, ModerateAction) error { n++; return nil }}, PermChatModerate)
	for i := 0; i < modBurst+3; i++ {
		var m map[string]any
		_ = json.Unmarshal(p.hostCall(context.Background(), "chat.delete", []byte(`{"messageId":"m1"}`)), &m)
		if i >= modBurst && m["error"] != "rate limit exceeded" {
			t.Fatalf("попытка %d должна упереться в лимит: %v", i, m)
		}
	}
	if n != modBurst {
		t.Fatalf("прошло %d, ожидалось %d", n, modBurst)
	}
}

func TestChatModerateServiceErrorAndUnavailable(t *testing.T) {
	meta := baseMeta("mod")
	meta.Permissions = []string{PermChatModerate}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	var m map[string]any
	p := newTestPlugin(t, mod, Services{}, PermChatModerate)
	_ = json.Unmarshal(p.hostCall(context.Background(), "chat.ban", []byte(`{"userId":"1"}`)), &m)
	if m["error"] == nil {
		t.Fatal("без сервиса модерация недоступна")
	}
	p2 := newTestPlugin(t, &fakeModule{meta: meta, handler: mod.handler}, Services{Moderate: func(context.Context, ModerateAction) error { return errors.New("connect it again") }}, PermChatModerate)
	m = nil
	_ = json.Unmarshal(p2.hostCall(context.Background(), "chat.ban", []byte(`{"userId":"1"}`)), &m)
	if m["error"] != "connect it again" {
		t.Fatalf("ошибка хоста должна дойти до плагина: %v", m)
	}
}

// Subscribers — в этих тестах подписчиков нет: потоки net.local не запускаются.
func (b *fakeBus) Subscribers(string, string) int { return 0 }

func TestDeliverChat(t *testing.T) {
	meta := baseMeta("chat")
	meta.Permissions = []string{PermChatRead}
	meta.Subscriptions = []string{EventChatMessage}
	var mu sync.Mutex
	var got []string
	mod := &fakeModule{meta: meta, handler: func(_ *fakeInst, _ string, arg []byte) ([]byte, error) {
		mu.Lock()
		got = append(got, string(arg))
		mu.Unlock()
		return nil, nil
	}}
	p := newTestPlugin(t, mod, Services{})
	ev := map[string]any{"event": "message", "channel": "streamer", "message": map[string]any{"id": "m1", "text": "hi"}}
	if p.DeliverChat(ev) {
		t.Fatal("без разрешения chat.read чат не доставляется")
	}
	p.setGrants([]string{PermChatRead})
	if p.Deliver(EventChatMessage, ev) {
		t.Fatal("общий Deliver не должен пропускать чат мимо фильтра")
	}
	if !p.DeliverChat(ev) {
		t.Fatal("подписка и разрешение есть: событие должно быть доставлено")
	}
	waitFor(t, "chat event", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got[0], `"type":"chat.message"`) || !strings.Contains(got[0], `"event":"message"`) || !strings.Contains(got[0], `"text":"hi"`) {
		t.Fatalf("событие: %s", got[0])
	}
}

func TestDeliverChatNeedsSubscription(t *testing.T) {
	meta := baseMeta("quiet")
	meta.Permissions = []string{PermChatRead}
	mod := &fakeModule{meta: meta, handler: func(*fakeInst, string, []byte) ([]byte, error) { return nil, nil }}
	p := newTestPlugin(t, mod, Services{}, PermChatRead)
	if p.DeliverChat(map[string]any{"event": "message"}) {
		t.Fatal("плагин без подписки chat.message чат не получает")
	}
}

func TestDeliverCommand(t *testing.T) {
	meta := baseMeta("cmd")
	meta.Permissions = []string{PermChatCommandRead}
	meta.Subscriptions = []string{EventChatCommand}
	meta.Commands = []string{"np"}
	var mu sync.Mutex
	var got []string
	mod := &fakeModule{meta: meta, handler: func(_ *fakeInst, _ string, arg []byte) ([]byte, error) {
		mu.Lock()
		got = append(got, string(arg))
		mu.Unlock()
		return nil, nil
	}}
	p := newTestPlugin(t, mod, Services{})
	c := ChatCommand{Command: "np", Args: []string{"a"}, User: "viewer"}
	if p.DeliverCommand(c) {
		t.Fatal("без разрешения команда не доставляется")
	}
	p.setGrants([]string{PermChatCommandRead})
	if p.DeliverCommand(ChatCommand{Command: "other"}) {
		t.Fatal("команда, которую плагин не объявил, не доставляется")
	}
	if p.Deliver(EventChatCommand, c) {
		t.Fatal("общий Deliver не должен пропускать команды мимо фильтра")
	}
	if !p.DeliverCommand(c) {
		t.Fatal("разрешено и объявлено: должна быть доставлена")
	}
	waitFor(t, "command event", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got[0], `"type":"chat.command"`) || !strings.Contains(got[0], `"command":"np"`) || !strings.Contains(got[0], `"user":"viewer"`) {
		t.Fatalf("событие: %s", got[0])
	}
}
