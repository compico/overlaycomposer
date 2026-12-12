package twitch

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
)

// Сообщения, которые AutoMod Twitch задержал до решения модератора. В чат (IRC) они не попадают, поэтому приходят только отсюда:
// automod.message.hold — сообщение задержано, automod.message.update — по нему принято решение (или оно просрочено).
const (
	automodHoldType   = "automod.message.hold"
	automodUpdateType = "automod.message.update"
)

// Статусы AutoModEvent.Status (событие update).
const (
	AutoModApproved = "approved"
	AutoModDenied   = "denied"
	AutoModExpired  = "expired"
)

// AutoModSpan — слово, которое поймал AutoMod или список блокируемых слов: позиции в тексте (в символах, конец не включается).
type AutoModSpan struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// AutoModEvent — нормализованное событие automod.message.hold / .update. Текст и ники — данные зрителей (недоверенные).
type AutoModEvent struct {
	Event      string        `json:"event"` // hold | update
	MessageID  string        `json:"messageId"`
	UserID     string        `json:"userId"`
	Login      string        `json:"login"`
	Name       string        `json:"name"`
	Text       string        `json:"text"`
	Reason     string        `json:"reason"`   // automod | blocked_term
	Category   string        `json:"category"` // для automod: например sexual, aggression; для blocked_term пусто
	Level      int           `json:"level"`    // 1..4 для automod, иначе 0
	Boundaries []AutoModSpan `json:"boundaries"`
	HeldAt     time.Time     `json:"heldAt"`
	Status     string        `json:"status,omitempty"` // только update: approved | denied | expired
}

type automodSpanWire struct {
	Start int `json:"start_pos"`
	End   int `json:"end_pos"`
}

type automodWire struct {
	UserID    string `json:"user_id"`
	UserLogin string `json:"user_login"`
	UserName  string `json:"user_name"`
	MessageID string `json:"message_id"`
	Message   struct {
		Text string `json:"text"`
	} `json:"message"`
	Reason   string `json:"reason"`   // версия 2
	Category string `json:"category"` // версия 1
	Level    int    `json:"level"`    // версия 1
	Automod  *struct {
		Category   string            `json:"category"`
		Level      int               `json:"level"`
		Boundaries []automodSpanWire `json:"boundaries"`
	} `json:"automod"`
	BlockedTerm *struct {
		Terms []struct {
			Boundary automodSpanWire `json:"boundary"`
		} `json:"terms_found"`
	} `json:"blocked_term"`
	HeldAt time.Time `json:"held_at"`
	Status string    `json:"status"`
}

// parseAutoMod разбирает событие hold или update; версии 1 и 2 различаются только расположением category/level и причиной.
func parseAutoMod(typ string, raw json.RawMessage) (AutoModEvent, error) {
	var w automodWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return AutoModEvent{}, err
	}
	if w.MessageID == "" || w.UserID == "" {
		return AutoModEvent{}, errors.New("automod event without message or user id")
	}
	ev := AutoModEvent{
		Event: "hold", MessageID: w.MessageID, UserID: w.UserID, Login: w.UserLogin, Name: w.UserName,
		Text: w.Message.Text, Reason: w.Reason, Category: w.Category, Level: w.Level, HeldAt: w.HeldAt,
		Boundaries: []AutoModSpan{},
	}
	if typ == automodUpdateType {
		ev.Event = "update"
		ev.Status = strings.ToLower(w.Status)
	}
	if ev.Reason == "" {
		ev.Reason = "automod"
	}
	if w.Automod != nil {
		ev.Category, ev.Level = w.Automod.Category, w.Automod.Level
		for _, b := range w.Automod.Boundaries {
			ev.Boundaries = append(ev.Boundaries, AutoModSpan{Start: b.Start, End: b.End + 1})
		}
	}
	if w.BlockedTerm != nil {
		for _, t := range w.BlockedTerm.Terms {
			ev.Boundaries = append(ev.Boundaries, AutoModSpan{Start: t.Boundary.Start, End: t.Boundary.End + 1})
		}
	}
	return ev, nil
}

// NewAutoModSource — отдельный сеанс EventSub для сообщений, задержанных AutoMod: подписки на hold и update (сначала версия 2, затем 1),
// модератор в condition — сам стример. Нужен скоуп moderator:manage:automod: пока его нет, состояние — unavailable.
// onEvent вызывается по порядку, в одной горутине.
func (m *Manager) NewAutoModSource(onEvent func(AutoModEvent), onState func(state, detail string)) *EventSub {
	if onState == nil {
		onState = func(string, string) {}
	}
	e := &EventSub{m: m, wsURL: eventSubURL, dialer: dialWS, grace: keepaliveGrace, onState: onState, seen: map[string]bool{},
		subs: []subSpec{
			{Type: automodHoldType, Versions: []string{"2", "1"}, Moderator: true},
			{Type: automodUpdateType, Versions: []string{"2", "1"}, Moderator: true},
		},
		need: []string{ScopeManageAutomod}}
	e.handle = func(typ string, raw json.RawMessage) {
		if typ != automodHoldType && typ != automodUpdateType {
			return
		}
		ev, err := parseAutoMod(typ, raw)
		if err != nil {
			slog.Warn("twitch eventsub: событие AutoMod не разобрано", "err", err)
			return
		}
		onEvent(ev)
	}
	return e
}
