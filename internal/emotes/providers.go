package emotes

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// ---- 7TV (https://7tv.io/v3) ----

type stvEmote struct {
	ID    string `json:"id"`
	Name  string `json:"name"` // имя в этом наборе: канал мог переименовать смайл
	Flags int    `json:"flags"`
	Data  struct {
		Flags int `json:"flags"`
	} `json:"data"`
}

const (
	stvActiveZeroWidth = 1 << 0 // флаг смайла в наборе
	stvEmoteZeroWidth  = 1 << 8 // флаг самого смайла
)

func parse7TV(body []byte, global bool) ([]Emote, error) {
	var list []stvEmote
	if global {
		var v struct {
			Emotes []stvEmote `json:"emotes"`
		}
		if err := json.Unmarshal(body, &v); err != nil {
			return nil, err
		}
		list = v.Emotes
	} else {
		var v struct {
			Set *struct {
				Emotes []stvEmote `json:"emotes"`
			} `json:"emote_set"`
		}
		if err := json.Unmarshal(body, &v); err != nil {
			return nil, err
		}
		if v.Set != nil {
			list = v.Set.Emotes
		}
	}
	out := make([]Emote, 0, len(list))
	for _, e := range list {
		if !idRe.MatchString(e.ID) || !validName(e.Name) {
			continue
		}
		out = append(out, Emote{ID: e.ID, Name: e.Name, Provider: Provider7TV, URL: "https://cdn.7tv.app/emote/" + e.ID + "/3x.webp",
			ZeroWidth: e.Flags&stvActiveZeroWidth != 0 || e.Data.Flags&stvEmoteZeroWidth != 0})
	}
	return out, nil
}

func (r *Resolver) seventv(ctx context.Context, key string) ([]Emote, error) {
	u := "https://7tv.io/v3/emote-sets/global"
	if key != "" {
		u = "https://7tv.io/v3/users/twitch/" + key
	}
	b, err := r.get(ctx, u)
	if err != nil {
		return nil, err
	}
	return parse7TV(b, key == "")
}

// ---- BTTV (https://api.betterttv.net/3) ----

type bttvEmote struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// Смайлы BTTV, которые рисуются поверх соседнего (список самого BTTV: «zero-width»).
var bttvOverlay = map[string]bool{"SoSnowy": true, "IceCold": true, "SantaHat": true, "TopHat": true, "ReinDeer": true, "CandyCane": true, "cvMask": true, "cvHazmat": true}

func parseBTTV(body []byte, global bool) ([]Emote, error) {
	var list []bttvEmote
	if global {
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, err
		}
	} else {
		var v struct {
			Channel []bttvEmote `json:"channelEmotes"`
			Shared  []bttvEmote `json:"sharedEmotes"`
		}
		if err := json.Unmarshal(body, &v); err != nil {
			return nil, err
		}
		list = append(v.Channel, v.Shared...)
	}
	out := make([]Emote, 0, len(list))
	for _, e := range list {
		if !idRe.MatchString(e.ID) || !validName(e.Code) {
			continue
		}
		out = append(out, Emote{ID: e.ID, Name: e.Code, Provider: ProviderBTTV, URL: "https://cdn.betterttv.net/emote/" + e.ID + "/3x.webp", ZeroWidth: bttvOverlay[e.Code]})
	}
	return out, nil
}

func (r *Resolver) bttv(ctx context.Context, key string) ([]Emote, error) {
	u := "https://api.betterttv.net/3/cached/emotes/global"
	if key != "" {
		u = "https://api.betterttv.net/3/cached/users/twitch/" + key
	}
	b, err := r.get(ctx, u)
	if err != nil {
		return nil, err
	}
	return parseBTTV(b, key == "")
}

// ---- FFZ (https://api.frankerfacez.com/v1) ----

type ffzSet struct {
	Emoticons []struct {
		ID   int               `json:"id"`
		Name string            `json:"name"`
		URLs map[string]string `json:"urls"` // масштаб → ссылка
	} `json:"emoticons"`
}

// ffzURL берёт самую крупную картинку и принимает её, только если это https на cdn.frankerfacez.com/emote/….
func ffzURL(urls map[string]string) string {
	scales := make([]int, 0, len(urls))
	for k := range urls {
		if n, err := strconv.Atoi(k); err == nil {
			scales = append(scales, n)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(scales)))
	for _, n := range scales {
		raw := urls[strconv.Itoa(n)]
		if strings.HasPrefix(raw, "//") {
			raw = "https:" + raw
		}
		u, err := url.Parse(raw)
		if err == nil && u.Scheme == "https" && u.Host == "cdn.frankerfacez.com" && strings.HasPrefix(u.Path, "/emote/") && u.RawQuery == "" {
			return u.String()
		}
	}
	return ""
}

func ffzEmotes(sets map[string]ffzSet, ids []int) []Emote {
	var out []Emote
	for _, id := range ids {
		for _, e := range sets[strconv.Itoa(id)].Emoticons {
			link := ffzURL(e.URLs)
			if e.ID <= 0 || link == "" || !validName(e.Name) {
				continue
			}
			out = append(out, Emote{ID: strconv.Itoa(e.ID), Name: e.Name, Provider: ProviderFFZ, URL: link})
		}
	}
	return out
}

func parseFFZ(body []byte, global bool) ([]Emote, error) {
	if global {
		var v struct {
			Default []int             `json:"default_sets"`
			Sets    map[string]ffzSet `json:"sets"`
		}
		if err := json.Unmarshal(body, &v); err != nil {
			return nil, err
		}
		return ffzEmotes(v.Sets, v.Default), nil
	}
	var v struct {
		Room struct {
			Set int `json:"set"`
		} `json:"room"`
		Sets map[string]ffzSet `json:"sets"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	return ffzEmotes(v.Sets, []int{v.Room.Set}), nil
}

func (r *Resolver) ffz(ctx context.Context, key string) ([]Emote, error) {
	u := "https://api.frankerfacez.com/v1/set/global"
	if key != "" {
		u = "https://api.frankerfacez.com/v1/room/id/" + key
	}
	b, err := r.get(ctx, u)
	if err != nil {
		return nil, err
	}
	return parseFFZ(b, key == "")
}
