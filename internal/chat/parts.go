package chat

import (
	"regexp"
	"sort"

	"github.com/compico/overlaycomposer/internal/emotes"
)

const emoteBase = "https://static-cdn.jtvnw.net/emoticons/v2/"

var emoteIDRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

// Part — кусок сообщения: обычный текст (Text) или смайл (Emote) с готовой ссылкой на картинку. Provider пуст у смайлов Twitch, у
// остальных — 7tv, bttv или ffz. Смайлы сторонних сервисов добавляет сервер по словам текста; у зрителя подделать кусок со смайлом нельзя.
// Потребителю не нужно считать позиции в тексте: достаточно пройти по Parts и вывести каждый кусок.
type Part struct {
	Text  string `json:"text,omitempty"`
	Emote string `json:"emote,omitempty"` // id смайла (у Twitch — число, у остальных — id сервиса)
	Name  string `json:"name,omitempty"`  // как смайл написан в тексте («Kappa»)
	URL   string `json:"url,omitempty"`   // картинка 3.0 для тёмного фона; анимированная, если смайл анимированный

	Provider  string `json:"provider,omitempty"`  // "" — Twitch; 7tv | bttv | ffz
	ZeroWidth bool   `json:"zeroWidth,omitempty"` // смайл рисуется поверх предыдущего (7TV и BTTV «нулевой ширины»)
}

// splitter режет текст по смайлам сторонних сервисов (emotes.Resolver).
type splitter interface {
	Split(roomID, text string) []emotes.Segment
}

// withThirdParty заменяет в текстовых кусках слова-смайлы 7TV, BTTV и FFZ кусками со смайлами. Смайлы Twitch (куски с Emote)
// остаются как есть: из тегов Twitch они главнее.
func withThirdParty(sp splitter, roomID string, parts []Part) []Part {
	out := make([]Part, 0, len(parts))
	for _, p := range parts {
		if p.Emote != "" || p.Text == "" {
			out = append(out, p)
			continue
		}
		for _, s := range sp.Split(roomID, p.Text) {
			if s.Emote == nil {
				out = append(out, Part{Text: s.Text})
				continue
			}
			e := s.Emote
			out = append(out, Part{Emote: e.ID, Name: e.Name, URL: e.URL, Provider: e.Provider, ZeroWidth: e.ZeroWidth})
		}
	}
	return out
}

// EmoteURL — ссылка на картинку смайла Twitch по id. Пустая строка, если id не похож на id смайла.
func EmoteURL(id string) string {
	if !emoteIDRe.MatchString(id) {
		return ""
	}
	return emoteBase + id + "/default/dark/3.0"
}

// buildParts режет текст на куски по позициям смайлов (позиции — в символах Unicode, включительно). Смайлы с негодным
// id или позициями вне текста и пересекающиеся остаются обычным текстом.
func buildParts(text string, emotes []Emote) []Part {
	runes := []rune(text)
	sorted := append([]Emote(nil), emotes...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Start < sorted[j].Start })
	parts := []Part{}
	pos := 0
	for _, e := range sorted {
		if e.Start < pos || e.End < e.Start || e.End >= len(runes) || EmoteURL(e.ID) == "" {
			continue
		}
		if e.Start > pos {
			parts = append(parts, Part{Text: string(runes[pos:e.Start])})
		}
		parts = append(parts, Part{Emote: e.ID, Name: string(runes[e.Start : e.End+1]), URL: EmoteURL(e.ID)})
		pos = e.End + 1
	}
	if pos < len(runes) {
		parts = append(parts, Part{Text: string(runes[pos:])})
	}
	return parts
}
