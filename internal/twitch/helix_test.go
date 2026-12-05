package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type helixCall struct {
	Method, Path, Query, Auth, ClientID string
	Body                                map[string]any
}

type helixFake struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []helixCall
	// manageable — id наград, созданных «нашим» приложением
	manageable map[string]bool
	// reject — подписки EventSub, которые Twitch отвергает: ключ «тип@версия»
	reject map[string]bool
}

func newHelixFake(t *testing.T) *helixFake {
	f := &helixFake{manageable: map[string]bool{"mine": true}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c := helixCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), ClientID: r.Header.Get("Client-Id")}
		_ = json.Unmarshal(raw, &c.Body)
		f.mu.Lock()
		f.calls = append(f.calls, c)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/helix/channel_points/custom_rewards":
			if r.URL.Query().Get("only_manageable_rewards") == "true" {
				_, _ = w.Write([]byte(`{"data":[{"id":"mine","title":"Track","cost":500,"is_enabled":true}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"mine","title":"Track","cost":500,"prompt":"link","is_user_input_required":true,"is_enabled":true},{"id":"other","title":"Hydrate","cost":100,"is_enabled":false}]}`))
		case r.Method == "POST" && r.URL.Path == "/helix/channel_points/custom_rewards":
			_, _ = w.Write([]byte(`{"data":[{"id":"new1","title":"Order","cost":300,"is_user_input_required":true,"is_enabled":true}]}`))
		case r.Method == "PATCH" && r.URL.Path == "/helix/channel_points/custom_rewards/redemptions":
			if !f.manageable[r.URL.Query().Get("reward_id")] {
				w.WriteHeader(403)
				_, _ = w.Write([]byte(`{"message":"The broadcaster is not the owner of this reward"}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{}]}`))
		case r.Method == "GET" && r.URL.Path == "/helix/channels":
			_, _ = w.Write([]byte(`{"data":[{"broadcaster_id":"42","title":"Speedrun","game_id":"490","game_name":"Dark Souls III"}]}`))
		case r.Method == "PATCH" && r.URL.Path == "/helix/channels":
			w.WriteHeader(204)
		case r.Method == "GET" && r.URL.Path == "/helix/chat/badges/global":
			_, _ = w.Write([]byte(`{"data":[{"set_id":"moderator","versions":[{"id":"1","image_url_1x":"https://static-cdn.jtvnw.net/badges/v1/m/1","image_url_2x":"https://static-cdn.jtvnw.net/badges/v1/m/2","image_url_4x":"https://static-cdn.jtvnw.net/badges/v1/m/3","title":"Moderator"}]}]}`))
		case r.Method == "GET" && r.URL.Path == "/helix/chat/badges":
			_, _ = w.Write([]byte(`{"data":[{"set_id":"subscriber","versions":[{"id":"12","image_url_1x":"https://static-cdn.jtvnw.net/badges/v1/s/1","image_url_2x":"https://static-cdn.jtvnw.net/badges/v1/s/2","title":"12-Month Subscriber"}]}]}`))
		case r.Method == "GET" && r.URL.Path == "/helix/search/categories":
			_, _ = w.Write([]byte(`{"data":[{"id":"490","name":"Dark Souls III","box_art_url":"https://static-cdn.jtvnw.net/ttv-boxart/490-52x72.jpg"},{"id":"491","name":"Dark Souls Remastered","box_art_url":"https://evil.example/a.jpg"}]}`))
		case r.Method == "GET" && r.URL.Path == "/helix/games/top":
			_, _ = w.Write([]byte(`{"data":[{"id":"1","name":"Just Chatting","box_art_url":"https://static-cdn.jtvnw.net/ttv-boxart/1-{width}x{height}.jpg"},{"id":"2","name":"Minecraft"}]}`))
		case r.Method == "GET" && r.URL.Path == "/helix/games":
			_, _ = w.Write([]byte(`{"data":[{"id":"490","name":"Dark Souls III","box_art_url":"https://static-cdn.jtvnw.net/ttv-boxart/490-{width}x{height}.jpg"}]}`))
		case r.Method == "DELETE" && r.URL.Path == "/helix/moderation/chat":
			w.WriteHeader(204)
		case r.Method == "POST" && r.URL.Path == "/helix/moderation/bans":
			_, _ = w.Write([]byte(`{"data":[{}]}`))
		case r.Method == "POST" && r.URL.Path == "/helix/moderation/automod/message":
			w.WriteHeader(204)
		case r.Method == "POST" && r.URL.Path == "/helix/eventsub/subscriptions":
			typ, _ := c.Body["type"].(string)
			ver, _ := c.Body["version"].(string)
			if f.reject[typ+"@"+ver] {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"message":"subscription type and version is not supported"}`))
				return
			}
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"data":[{}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *helixFake) last() helixCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func (f *helixFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// newRewardsManager — менеджер с подключённым стримером (id 42), указывающий на поддельный Helix.
func newRewardsManager(t *testing.T, scopes ...string) (*Manager, *helixFake, *mem) {
	t.Helper()
	f := newHelixFake(t)
	st := newMem()
	st.set[keyClientID] = "cid"
	st.set[keyClientSecret] = "sec"
	if scopes == nil {
		scopes = []string{ScopeReadRedemptions, ScopeManageRedemptions}
	}
	st.accs[RoleStreamer] = Account{Role: RoleStreamer, UserID: "42", Login: "me", Scopes: scopes, AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}
	m := New(st)
	m.UseAPIBase(f.srv.URL)
	return m, f, st
}

func TestRewardsMarksManageable(t *testing.T) {
	m, f, _ := newRewardsManager(t)
	rs, err := m.Rewards(context.Background())
	if err != nil || len(rs) != 2 {
		t.Fatalf("%v %+v", err, rs)
	}
	if !rs[0].Manageable || rs[0].ID != "mine" || !rs[0].InputRequired || rs[1].Manageable || rs[1].Enabled {
		t.Fatalf("%+v", rs)
	}
	c := f.last()
	if c.Auth != "Bearer tok" || c.ClientID != "cid" {
		t.Fatalf("заголовки: %+v", c)
	}
	if f.calls[0].Query != "broadcaster_id=42" {
		t.Fatalf("broadcaster_id должен браться из аккаунта: %q", f.calls[0].Query)
	}
}

func TestCreateRewardAndUpdateRedemption(t *testing.T) {
	m, f, _ := newRewardsManager(t)
	r, err := m.CreateReward(context.Background(), NewReward{Title: " Order ", Cost: 300, Prompt: "link", InputRequired: true})
	if err != nil || r.ID != "new1" || !r.Manageable {
		t.Fatalf("%v %+v", err, r)
	}
	if b := f.last().Body; b["title"] != "Order" || b["cost"] != float64(300) || b["is_user_input_required"] != true {
		t.Fatalf("тело: %+v", b)
	}
	if err := m.UpdateRedemption(context.Background(), "mine", "red1", RedemptionFulfilled); err != nil {
		t.Fatal(err)
	}
	c := f.last()
	if c.Method != "PATCH" || c.Query != "broadcaster_id=42&id=red1&reward_id=mine" || c.Body["status"] != "FULFILLED" {
		t.Fatalf("%+v", c)
	}
}

func TestRewardsSadPaths(t *testing.T) {
	ctx := context.Background()
	m, f, _ := newRewardsManager(t)
	for name, n := range map[string]NewReward{
		"пустое название":       {Title: " ", Cost: 100},
		"длинное название":      {Title: strings.Repeat("ж", 46), Cost: 100},
		"нулевая стоимость":     {Title: "A", Cost: 0},
		"слишком длинный текст": {Title: "A", Cost: 1, Prompt: strings.Repeat("ж", 201)},
	} {
		if _, err := m.CreateReward(ctx, n); err == nil {
			t.Errorf("%s: ошибка ожидалась", name)
		}
	}
	if f.count() != 0 {
		t.Fatalf("при отказе запросов к Twitch быть не должно: %d", f.count())
	}
	// чужая награда: Twitch отвечает 403 — ошибка доходит как есть
	if err := m.UpdateRedemption(ctx, "other", "r", RedemptionCanceled); err == nil {
		t.Fatal("для чужой награды ожидалась ошибка")
	}
	if err := m.UpdateRedemption(ctx, "mine", "r", "PENDING"); err == nil {
		t.Fatal("неизвестный статус")
	}
	if err := m.UpdateRedemption(ctx, "", "r", RedemptionFulfilled); err == nil {
		t.Fatal("пустой id награды")
	}
}

func TestRewardsNeedScopesAndAccount(t *testing.T) {
	m, f, _ := newRewardsManager(t, "chat:read", "chat:edit") // старое подключение без прав на награды
	if _, err := m.Rewards(context.Background()); !errors.Is(err, ErrNeedScopes) {
		t.Fatalf("ожидалась ErrNeedScopes: %v", err)
	}
	m2 := New(newMem())
	if _, err := m2.Rewards(context.Background()); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("ожидалась ErrNoAccount: %v", err)
	}
	if f.count() != 0 {
		t.Fatal("без прав запросов к Twitch быть не должно")
	}
}

func TestDeleteChatMessage(t *testing.T) {
	m, f, _ := newRewardsManager(t, ScopeManageChatMessages)
	if err := m.DeleteChatMessage(context.Background(), "abc-123"); err != nil {
		t.Fatal(err)
	}
	c := f.last()
	if c.Method != "DELETE" || c.Path != "/helix/moderation/chat" || c.Auth != "Bearer tok" {
		t.Fatalf("%+v", c)
	}
	for _, want := range []string{"broadcaster_id=42", "moderator_id=42", "message_id=abc-123"} {
		if !strings.Contains(c.Query, want) {
			t.Fatalf("в запросе нет %s: %s", want, c.Query)
		}
	}
	if err := m.DeleteChatMessage(context.Background(), "../x"); !errors.Is(err, ErrInvalidModeration) {
		t.Fatalf("плохой id принят: %v", err)
	}
}

func TestBanAndTimeout(t *testing.T) {
	m, f, _ := newRewardsManager(t, ScopeManageBans)
	ctx := context.Background()
	if err := m.Ban(ctx, "777", 600, "spam"); err != nil {
		t.Fatal(err)
	}
	c := f.last()
	data, _ := c.Body["data"].(map[string]any)
	if c.Method != "POST" || c.Path != "/helix/moderation/bans" || data["user_id"] != "777" || data["duration"] != float64(600) || data["reason"] != "spam" || !strings.Contains(c.Query, "moderator_id=42") {
		t.Fatalf("timeout: %+v", c)
	}
	if err := m.Ban(ctx, "777", 0, ""); err != nil {
		t.Fatal(err)
	}
	data, _ = f.last().Body["data"].(map[string]any)
	if _, has := data["duration"]; has || data["user_id"] != "777" {
		t.Fatalf("бан не должен нести duration: %+v", data)
	}
	n := f.count()
	for _, bad := range []struct {
		id  string
		sec int
	}{{"", 0}, {"a b", 0}, {"777", -1}, {"777", maxTimeoutSeconds + 1}} {
		if err := m.Ban(ctx, bad.id, bad.sec, ""); !errors.Is(err, ErrInvalidModeration) {
			t.Fatalf("%+v принято: %v", bad, err)
		}
	}
	if f.count() != n {
		t.Fatal("неверные запросы дошли до Twitch")
	}
}

func TestModerationNeedsScopes(t *testing.T) {
	m, f, _ := newRewardsManager(t) // только права на награды: старое подключение
	if err := m.DeleteChatMessage(context.Background(), "abc"); !errors.Is(err, ErrNeedScopes) {
		t.Fatalf("ожидалась ErrNeedScopes: %v", err)
	}
	if err := m.Ban(context.Background(), "777", 0, ""); !errors.Is(err, ErrNeedScopes) || f.count() != 0 {
		t.Fatalf("ожидалась ErrNeedScopes без обращения к Twitch: %v", err)
	}
}

func TestChannelInfo(t *testing.T) {
	m, f, _ := newRewardsManager(t) // прав на изменение не нужно
	want := ChannelInfo{Title: "Speedrun", GameID: "490", GameName: "Dark Souls III", BoxArt: "https://static-cdn.jtvnw.net/ttv-boxart/490-104x144.jpg"}
	ci, err := m.ChannelInfo(context.Background())
	if err != nil || ci != want {
		t.Fatalf("%v %+v", err, ci)
	}
	if c := f.last(); c.Path != "/helix/games" || !strings.Contains(c.Query, "id=490") {
		t.Fatalf("%+v", c)
	}
	n := f.count()
	if ci, err := m.ChannelInfo(context.Background()); err != nil || ci != want || f.count() != n+1 { // картинка из кэша: только запрос канала
		t.Fatalf("%v %+v, запросов %d (было %d)", err, ci, f.count(), n)
	}
}

func TestUpdateChannel(t *testing.T) {
	m, f, _ := newRewardsManager(t, ScopeManageBroadcast)
	ctx := context.Background()
	title, game := "  New stream  ", "490"
	if err := m.UpdateChannel(ctx, &title, &game); err != nil {
		t.Fatal(err)
	}
	c := f.last()
	if c.Method != "PATCH" || c.Path != "/helix/channels" || c.Body["title"] != "New stream" || c.Body["game_id"] != "490" || !strings.Contains(c.Query, "broadcaster_id=42") {
		t.Fatalf("%+v", c)
	}
	zero := "0" // снять категорию
	if err := m.UpdateChannel(ctx, nil, &zero); err != nil {
		t.Fatal(err)
	}
	if b := f.last().Body; b["game_id"] != "0" || b["title"] != nil {
		t.Fatalf("тело: %+v", b)
	}
	n := f.count()
	empty, long, bad := " ", strings.Repeat("я", maxTitleRunes+1), "49 0"
	for _, a := range []struct{ t, g *string }{{nil, nil}, {&empty, nil}, {&long, nil}, {nil, &bad}} {
		if err := m.UpdateChannel(ctx, a.t, a.g); !errors.Is(err, ErrInvalidChannel) {
			t.Fatalf("принято: %v", err)
		}
	}
	if f.count() != n {
		t.Fatal("неверные запросы дошли до Twitch")
	}
	old, f2, _ := newRewardsManager(t) // подключение без права на изменение канала
	if err := old.UpdateChannel(ctx, &title, nil); !errors.Is(err, ErrNeedScopes) || f2.count() != 0 {
		t.Fatalf("ожидалась ErrNeedScopes без обращения к Twitch: %v", err)
	}
}

func TestSearchCategoriesCachesAndSkipsShortQueries(t *testing.T) {
	m, f, _ := newRewardsManager(t)
	ctx := context.Background()
	now := time.Now()
	m.now = func() time.Time { return now }

	for _, q := range []string{"", " ", "d"} {
		cs, err := m.SearchCategories(ctx, q, 10)
		if err != nil || len(cs) != 0 || cs == nil {
			t.Fatalf("%q: %v %v", q, cs, err)
		}
	}
	if f.count() != 0 {
		t.Fatal("короткий запрос ушёл в Twitch")
	}
	cs, err := m.SearchCategories(ctx, "dark  souls", 10)
	if err != nil || len(cs) != 2 || cs[0].Name != "Dark Souls III" {
		t.Fatalf("%v %+v", err, cs)
	}
	c := f.last()
	if c.Path != "/helix/search/categories" || !strings.Contains(c.Query, "query=dark+souls") || !strings.Contains(c.Query, "first=10") || strings.Contains(c.Query, "broadcaster_id") {
		t.Fatalf("%+v", c)
	}
	// тот же запрос в другом регистре и с лишними пробелами — из кэша
	if _, err := m.SearchCategories(ctx, " Dark Souls ", 10); err != nil || f.count() != 1 {
		t.Fatalf("кэш не сработал: %v, запросов %d", err, f.count())
	}
	now = now.Add(searchCacheTTL + time.Second) // кэш протух
	if _, err := m.SearchCategories(ctx, "dark souls", 10); err != nil || f.count() != 2 {
		t.Fatalf("протухший кэш: %v, запросов %d", err, f.count())
	}
	if _, err := m.SearchCategories(ctx, strings.Repeat("a", maxSearchRunes+1), 10); !errors.Is(err, ErrInvalidChannel) {
		t.Fatalf("слишком длинный запрос принят: %v", err)
	}
}

func TestTopCategoriesCached(t *testing.T) {
	m, f, st := newRewardsManager(t)
	// Часы сдвигаются больше чем на час: токен должен жить дольше, иначе менеджер пойдёт обновлять его.
	acc := st.accs[RoleStreamer]
	acc.ExpiresAt = time.Now().Add(24 * time.Hour)
	st.accs[RoleStreamer] = acc
	ctx := context.Background()
	now := time.Now()
	m.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		cs, err := m.TopCategories(ctx)
		if err != nil || len(cs) != 2 || cs[1].Name != "Minecraft" || cs[0].BoxArt != "https://static-cdn.jtvnw.net/ttv-boxart/1-104x144.jpg" || cs[1].BoxArt != "" {
			t.Fatalf("%v %+v", err, cs)
		}
	}
	if f.count() != 1 || !strings.Contains(f.last().Query, "first=100") {
		t.Fatalf("запросов %d: %+v", f.count(), f.last())
	}
	now = now.Add(topCacheTTL + time.Second)
	if _, err := m.TopCategories(ctx); err != nil || f.count() != 2 {
		t.Fatalf("после TTL: %v, запросов %d", err, f.count())
	}
}

func TestBoxArtURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://static-cdn.jtvnw.net/ttv-boxart/1-{width}x{height}.jpg": "https://static-cdn.jtvnw.net/ttv-boxart/1-104x144.jpg",
		"https://static-cdn.jtvnw.net/ttv-boxart/1_IGDB-52x72.jpg":       "https://static-cdn.jtvnw.net/ttv-boxart/1_IGDB-104x144.jpg",
		"https://evil.example/a-52x72.jpg":                               "",
		"http://static-cdn.jtvnw.net/a-52x72.jpg":                        "",
		"": "",
	} {
		if got := boxArtURL(in); got != want {
			t.Errorf("%q: %q, ожидалось %q", in, got, want)
		}
	}
}

func TestChatBadges(t *testing.T) {
	m, f, _ := newRewardsManager(t) // права не нужны
	g, err := m.ChatBadges(context.Background(), "")
	if err != nil || len(g) != 1 || g[0].ID != "moderator" || g[0].Versions[0].ImageURL != "https://static-cdn.jtvnw.net/badges/v1/m/3" || g[0].Versions[0].Title != "Moderator" {
		t.Fatalf("%v %+v", err, g)
	}
	if c := f.last(); c.Path != "/helix/chat/badges/global" || c.Query != "" || c.Auth != "Bearer tok" {
		t.Fatalf("global: %+v", c)
	}
	// у значка канала нет 4x: берётся самая крупная из оставшихся
	c, err := m.ChatBadges(context.Background(), "77")
	if err != nil || len(c) != 1 || c[0].Versions[0].ID != "12" || c[0].Versions[0].ImageURL != "https://static-cdn.jtvnw.net/badges/v1/s/2" {
		t.Fatalf("%v %+v", err, c)
	}
	if call := f.last(); call.Path != "/helix/chat/badges" || call.Query != "broadcaster_id=77" {
		t.Fatalf("channel: %+v", call)
	}
}
