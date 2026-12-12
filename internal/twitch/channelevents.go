package twitch

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// События канала для плагинов: фоллоу, подписки, подарки, продления, биты и входящие рейды (EventSub, отдельный сеанс).
const (
	evFollowType = "channel.follow"
	evSubType    = "channel.subscribe"
	evGiftType   = "channel.subscription.gift"
	evResubType  = "channel.subscription.message"
	evCheerType  = "channel.cheer"
	evRaidType   = "channel.raid"
)

// Виды ChannelEvent.Kind.
const (
	KindFollow = "follow"
	KindSub    = "sub"
	KindResub  = "resub"
	KindGift   = "gift"
	KindCheer  = "cheer"
	KindRaid   = "raid"
)

// ChannelEvent — нормализованное событие канала. Ники и тексты — данные зрителей (недоверенные).
// Count: gift — сколько подписок подарено, cheer — битсов, raid — зрителей, resub — месяцев всего.
// Анонимные подарки и биты приходят с Anonymous=true и пустыми UserID/Login/Name.
type ChannelEvent struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"` // уникален для события; по нему отсекаются повторы
	UserID    string    `json:"userId"`
	Login     string    `json:"login"`
	Name      string    `json:"name"`
	Anonymous bool      `json:"anonymous"`
	Tier      string    `json:"tier"` // подписки: 1, 2 или 3
	Count     int       `json:"count"`
	Streak    int       `json:"streak"`  // resub: месяцев подряд, если стример его открыл
	Message   string    `json:"message"` // resub и cheer: сообщение зрителя
	At        time.Time `json:"at"`
}

type channelEventWire struct {
	UserID           string          `json:"user_id"`
	UserLogin        string          `json:"user_login"`
	UserName         string          `json:"user_name"`
	FromID           string          `json:"from_broadcaster_user_id"`
	FromLogin        string          `json:"from_broadcaster_user_login"`
	FromName         string          `json:"from_broadcaster_user_name"`
	Viewers          int             `json:"viewers"`
	FollowedAt       time.Time       `json:"followed_at"`
	Tier             string          `json:"tier"`
	IsGift           bool            `json:"is_gift"`
	IsAnonymous      bool            `json:"is_anonymous"`
	Total            int             `json:"total"`
	CumulativeMonths int             `json:"cumulative_months"`
	StreakMonths     *int            `json:"streak_months"`
	Bits             int             `json:"bits"`
	Message          json.RawMessage `json:"message"` // resub: {"text":…}, cheer: строка
}

func tierName(t string) string {
	switch t {
	case "1000":
		return "1"
	case "2000":
		return "2"
	case "3000":
		return "3"
	}
	return t
}

// messageText достаёт текст из message: у cheer это строка, у resub — объект с полем text.
func messageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.Text
	}
	return ""
}

// parseChannelEvent разбирает уведомление. ok=false — событие намеренно не отдаётся (подписка-подарок: её уже отражает gift).
func parseChannelEvent(typ string, raw json.RawMessage, now time.Time) (ev ChannelEvent, ok bool, err error) {
	var w channelEventWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return ChannelEvent{}, false, err
	}
	ev = ChannelEvent{UserID: w.UserID, Login: w.UserLogin, Name: w.UserName, Anonymous: w.IsAnonymous, At: now}
	switch typ {
	case evFollowType:
		ev.Kind = KindFollow
		if !w.FollowedAt.IsZero() {
			ev.At = w.FollowedAt
		}
	case evSubType:
		if w.IsGift {
			return ChannelEvent{}, false, nil
		}
		ev.Kind, ev.Tier = KindSub, tierName(w.Tier)
	case evGiftType:
		ev.Kind, ev.Tier, ev.Count = KindGift, tierName(w.Tier), w.Total
	case evResubType:
		ev.Kind, ev.Tier, ev.Count, ev.Message = KindResub, tierName(w.Tier), w.CumulativeMonths, messageText(w.Message)
		if w.StreakMonths != nil {
			ev.Streak = *w.StreakMonths
		}
	case evCheerType:
		ev.Kind, ev.Count, ev.Message = KindCheer, w.Bits, messageText(w.Message)
	case evRaidType:
		ev.Kind, ev.Count = KindRaid, w.Viewers
		ev.UserID, ev.Login, ev.Name = w.FromID, w.FromLogin, w.FromName
	default:
		return ChannelEvent{}, false, errors.New("unknown event type " + typ)
	}
	if ev.Anonymous {
		ev.UserID, ev.Login, ev.Name = "", "", ""
	} else if ev.UserID == "" && ev.Login == "" {
		return ChannelEvent{}, false, errors.New("channel event without user")
	}
	ev.ID = fmt.Sprintf("%s/%s/%d/%d", ev.Kind, ev.UserID, ev.At.UnixNano(), ev.Count)
	ev.Message = strings.TrimSpace(ev.Message)
	return ev, true, nil
}

// NewChannelEventsSource — отдельный сеанс EventSub для событий канала. Подписки необязательные: нет скоупа (аккаунт ещё не переподключён)
// или канал не аффилиат — недоступная подписка пропускается, остальные работают. onEvent вызывается по порядку, в одной горутине.
func (m *Manager) NewChannelEventsSource(onEvent func(ChannelEvent), onState func(state, detail string)) *EventSub {
	if onState == nil {
		onState = func(string, string) {}
	}
	e := &EventSub{m: m, wsURL: eventSubURL, dialer: dialWS, grace: keepaliveGrace, onState: onState, seen: map[string]bool{},
		subs: []subSpec{
			{Type: evFollowType, Versions: []string{"2"}, Moderator: true, Need: []string{ScopeReadFollowers}, Optional: true},
			{Type: evSubType, Versions: []string{"1"}, Need: []string{ScopeReadSubs}, Optional: true},
			{Type: evGiftType, Versions: []string{"1"}, Need: []string{ScopeReadSubs}, Optional: true},
			{Type: evResubType, Versions: []string{"1"}, Need: []string{ScopeReadSubs}, Optional: true},
			{Type: evCheerType, Versions: []string{"1"}, Need: []string{ScopeReadBits}, Optional: true},
			{Type: evRaidType, Versions: []string{"1"}, CondKey: "to_broadcaster_user_id", Optional: true},
		}}
	e.handle = func(typ string, raw json.RawMessage) {
		ev, ok, err := parseChannelEvent(typ, raw, time.Now().UTC())
		if err != nil {
			slog.Warn("twitch eventsub: событие канала не разобрано", "type", typ, "err", err)
			return
		}
		if ok {
			onEvent(ev)
		}
	}
	return e
}
