package chat

import (
	"strconv"
	"strings"
)

// Виды Notice.Kind.
const (
	NoticeSub            = "sub"
	NoticeResub          = "resub"
	NoticeSubGift        = "subgift"
	NoticeSubMysteryGift = "submysterygift"
	NoticeRaid           = "raid"
	NoticeWatchStreak    = "watchstreak"
)

// Notice — служебное сообщение чата Twitch (USERNOTICE): подписка, продление, подарки, входящий рейд, серия просмотров. Доходит
// событием notice, у которого в Message лежит этот Notice; текст зрителя (если он приложил) — Message.Text и Message.Parts.
type Notice struct {
	Kind      string `json:"kind"`
	Text      string `json:"text"`                // готовый текст Twitch (system-msg); недоверенный
	Tier      string `json:"tier,omitempty"`      // 1, 2, 3 или prime
	Months    int    `json:"months,omitempty"`    // sub, resub, subgift: месяцев всего
	Streak    int    `json:"streak,omitempty"`    // resub: месяцев подряд, если зритель открыл; watchstreak: стримов подряд
	Count     int    `json:"count,omitempty"`     // submysterygift: подарено; raid: зрителей
	Recipient string `json:"recipient,omitempty"` // subgift: кому подарили
}

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func tierOf(plan string) string {
	switch plan {
	case "Prime":
		return "prime"
	case "1000":
		return "1"
	case "2000":
		return "2"
	case "3000":
		return "3"
	}
	return ""
}

// noticeFrom строит сообщение с Notice из USERNOTICE. ok=false — вид сообщения нам не нужен (анонсы, модиверсари и т. п.), а также
// подарок подписки получателю массовой раздачи: о раздаче целиком уже сообщает submysterygift.
func noticeFrom(l ircLine) (Message, bool) {
	if l.Cmd != "USERNOTICE" || len(l.Params) < 1 || !strings.HasPrefix(l.Params[0], "#") {
		return Message{}, false
	}
	t := l.Tags
	n := Notice{Text: t["system-msg"]}
	login, name := strings.ToLower(t["login"]), t["display-name"]
	switch t["msg-id"] {
	case "sub":
		n.Kind, n.Tier, n.Months = NoticeSub, tierOf(t["msg-param-sub-plan"]), atoi(t["msg-param-cumulative-months"])
	case "resub":
		n.Kind, n.Tier, n.Months = NoticeResub, tierOf(t["msg-param-sub-plan"]), atoi(t["msg-param-cumulative-months"])
		if t["msg-param-should-share-streak"] == "1" {
			n.Streak = atoi(t["msg-param-streak-months"])
		}
	case "subgift":
		if t["msg-param-community-gift-id"] != "" {
			return Message{}, false
		}
		n.Kind, n.Tier, n.Months, n.Count = NoticeSubGift, tierOf(t["msg-param-sub-plan"]), atoi(t["msg-param-months"]), 1
		n.Recipient = t["msg-param-recipient-display-name"]
		if n.Recipient == "" {
			n.Recipient = t["msg-param-recipient-user-name"]
		}
	case "submysterygift":
		n.Kind, n.Tier, n.Count = NoticeSubMysteryGift, tierOf(t["msg-param-sub-plan"]), atoi(t["msg-param-mass-gift-count"])
	case "raid":
		n.Kind, n.Count = NoticeRaid, atoi(t["msg-param-viewerCount"])
		if v := strings.ToLower(t["msg-param-login"]); v != "" {
			login = v
		}
		if v := t["msg-param-displayName"]; v != "" {
			name = v
		}
	case "viewermilestone":
		if t["msg-param-category"] != "watch-streak" {
			return Message{}, false
		}
		n.Kind, n.Streak = NoticeWatchStreak, atoi(t["msg-param-value"])
	default:
		return Message{}, false
	}
	if name == "" {
		name = login
	}
	if n.Text == "" {
		n.Text = noticeText(n, name)
	}
	m := Message{
		ID: t["id"], Channel: strings.ToLower(l.Params[0][1:]), UserID: t["user-id"], Login: login, DisplayName: name, Color: t["color"],
		Badges: []string{}, Emotes: parseEmotes(t["emotes"]), RoomID: t["room-id"], Notice: &n,
	}
	if len(l.Params) > 1 {
		m.Text = l.Params[1]
	}
	if ms, err := strconv.ParseInt(t["tmi-sent-ts"], 10, 64); err == nil {
		m.Timestamp = ms
	}
	m.Parts = buildParts(m.Text, m.Emotes)
	return m, true
}

// noticeText — запасной текст, если Twitch не прислал system-msg.
func noticeText(n Notice, name string) string {
	switch n.Kind {
	case NoticeSub:
		return name + " subscribed"
	case NoticeResub:
		return name + " resubscribed for " + strconv.Itoa(n.Months) + " months"
	case NoticeSubGift:
		return name + " gifted a subscription to " + n.Recipient
	case NoticeSubMysteryGift:
		return name + " gifted " + strconv.Itoa(n.Count) + " subscriptions"
	case NoticeRaid:
		return name + " is raiding with " + strconv.Itoa(n.Count) + " viewers"
	case NoticeWatchStreak:
		return name + " watched " + strconv.Itoa(n.Streak) + " consecutive streams"
	}
	return name
}
