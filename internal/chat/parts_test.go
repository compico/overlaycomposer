package chat

import (
	"reflect"
	"strings"
	"testing"

	"github.com/compico/overlaycomposer/internal/emotes"
)

func TestBuildPartsSplitsTextAndEmotes(t *testing.T) {
	text := "Привет! Kappa :) Kappa"
	emotes := []Emote{{"25", 17, 21}, {"25", 8, 12}, {"1902", 14, 15}}
	got := buildParts(text, emotes)
	want := []Part{
		{Text: "Привет! "},
		{Emote: "25", Name: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/3.0"},
		{Text: " "},
		{Emote: "1902", Name: ":)", URL: "https://static-cdn.jtvnw.net/emoticons/v2/1902/default/dark/3.0"},
		{Text: " "},
		{Emote: "25", Name: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/3.0"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parts:\n got %+v\nwant %+v", got, want)
	}
}

func TestBuildPartsIgnoresBadEmotes(t *testing.T) {
	// позиции вне текста, пересечение, перевёрнутый диапазон и id с «/» не должны ломать разбор или попасть в ссылку
	got := buildParts("Kappa hi", []Emote{{"25", 0, 4}, {"25", 3, 6}, {"25", 6, 2}, {"a/b", 6, 7}, {"7", 5, 99}})
	want := []Part{
		{Emote: "25", Name: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/3.0"},
		{Text: " hi"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parts:\n got %+v\nwant %+v", got, want)
	}
}

func TestBuildPartsWithoutEmotes(t *testing.T) {
	if got := buildParts("просто текст", nil); !reflect.DeepEqual(got, []Part{{Text: "просто текст"}}) {
		t.Fatalf("parts: %+v", got)
	}
	if got := buildParts("", nil); got == nil || len(got) != 0 {
		t.Fatalf("пустой текст — пустой, но не nil список (JSON []): %#v", got)
	}
}

func TestEmoteURLRejectsOddIDs(t *testing.T) {
	for _, id := range []string{"", "a/b", "../x", "a b", "x?y"} {
		if EmoteURL(id) != "" {
			t.Fatalf("id %q не должен давать ссылку", id)
		}
	}
	if EmoteURL("emotesv2_abc123") == "" {
		t.Fatal("настоящий id вида emotesv2_… должен работать")
	}
}

type fakeSplitter map[string]*emotes.Emote

func (f fakeSplitter) Split(_ string, text string) []emotes.Segment {
	var segs []emotes.Segment
	for i, w := range strings.Split(text, " ") {
		if i > 0 {
			segs = append(segs, emotes.Segment{Text: " "})
		}
		if e, ok := f[w]; ok {
			segs = append(segs, emotes.Segment{Emote: e})
		} else if w != "" {
			segs = append(segs, emotes.Segment{Text: w})
		}
	}
	return segs
}

func TestWithThirdPartyReplacesWordsAndKeepsTwitchEmotes(t *testing.T) {
	sp := fakeSplitter{
		"KEKW": {ID: "a1", Name: "KEKW", URL: "https://cdn.7tv.app/emote/a1/3x.webp", Provider: "7tv"},
		"Hat":  {ID: "b2", Name: "Hat", URL: "https://cdn.betterttv.net/emote/b2/3x.webp", Provider: "bttv", ZeroWidth: true},
	}
	in := []Part{{Text: "go KEKW Hat now "}, {Emote: "25", Name: "Kappa", URL: EmoteURL("25")}, {Text: "KEKW"}}
	got := withThirdParty(sp, "42", in)
	want := []Part{
		{Text: "go"}, {Text: " "},
		{Emote: "a1", Name: "KEKW", URL: "https://cdn.7tv.app/emote/a1/3x.webp", Provider: "7tv"},
		{Text: " "},
		{Emote: "b2", Name: "Hat", URL: "https://cdn.betterttv.net/emote/b2/3x.webp", Provider: "bttv", ZeroWidth: true},
		{Text: " "}, {Text: "now"}, {Text: " "},
		{Emote: "25", Name: "Kappa", URL: EmoteURL("25")},
		{Emote: "a1", Name: "KEKW", URL: "https://cdn.7tv.app/emote/a1/3x.webp", Provider: "7tv"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\n got %+v\nwant %+v", got, want)
	}
	// слово «KEKW» в куске Twitch-смайла не трогается, пустой текст не ломает
	if got := withThirdParty(sp, "42", []Part{{Text: ""}}); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestMessageFromRoomID(t *testing.T) {
	l, ok := parseLine("@room-id=42;id=m1;user-id=7;display-name=V :v!v@v.tmi.twitch.tv PRIVMSG #chan :hi")
	if !ok {
		t.Fatal("строка не разобрана")
	}
	m, ok := messageFrom(l)
	if !ok || m.RoomID != "42" {
		t.Fatalf("%v %+v", ok, m)
	}
}

func TestServiceWithBadgesNilSafe(t *testing.T) {
	s := &Service{}
	m := Message{RoomID: "42"}
	s.withBadges(&m, "subscriber/12")
	if m.BadgeImages != nil {
		t.Fatal("без резолвера значков нет")
	}
}
