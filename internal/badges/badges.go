// Package badges — картинки значков чата Twitch (подписчик, модератор, VIP…). IRC отдаёт только имена в теге badges
// («subscriber/12,moderator/1»), а картинки лежат в Helix: глобальные наборы и наборы канала. Наборы загружаются в фоне и
// кэшируются, Resolve никогда не ждёт сеть: пока набор не загружен, значков нет. Принимаются только ссылки на
// static-cdn.jtvnw.net/badges/v1/…: чужой адрес в ответе не станет картинкой.
package badges

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	channelTTL = time.Hour
	globalTTL  = 6 * time.Hour
	retryTTL   = 2 * time.Minute // после сбоя
	maxSets    = 64              // сколько каналов держим в памяти
	maxTitle   = 120
	reqTimeout = 10 * time.Second
)

var (
	urlRe  = regexp.MustCompile(`^https://static-cdn\.jtvnw\.net/badges/v1/[A-Za-z0-9-]+/[1-4]$`)
	roomRe = regexp.MustCompile(`^[0-9]{1,20}$`)
	nameRe = regexp.MustCompile(`^[A-Za-z0-9_\-]{1,64}$`)
)

// Version — одна версия значка в наборе (у подписчика версия — месяцы).
type Version struct {
	ID    string
	Title string
	URL   string
}

// Set — набор значков: set_id и его версии.
type Set struct {
	ID       string
	Versions []Version
}

// Badge — найденный значок сообщения.
type Badge struct {
	Set     string `json:"set"`
	Version string `json:"version"`
	Title   string `json:"title"`
	URL     string `json:"url"`
}

// Fetcher загружает наборы; roomID "" — глобальные.
type Fetcher func(ctx context.Context, roomID string) ([]Set, error)

type entry struct {
	badges map[string]Badge // "set/version"
	at     time.Time
	ttl    time.Duration
}

// Resolver хранит наборы значков и подбирает картинки по тегу badges сообщения.
type Resolver struct {
	fetch Fetcher
	now   func() time.Time

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	sets    map[string]*entry // "" — глобальные
	loading map[string]bool
}

// New создаёт Resolver; глобальные наборы начинают загружаться сразу.
func New(fetch Fetcher) *Resolver {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Resolver{fetch: fetch, now: time.Now, ctx: ctx, cancel: cancel, sets: map[string]*entry{}, loading: map[string]bool{}}
	r.ensure("")
	return r
}

// Close прекращает загрузку.
func (r *Resolver) Close() { r.cancel() }

func (r *Resolver) ensure(key string) *entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.sets[key]
	if (e == nil || r.now().Sub(e.at) > e.ttl) && !r.loading[key] && r.ctx.Err() == nil {
		r.loading[key] = true
		go r.load(key)
	}
	return e
}

func (r *Resolver) load(key string) {
	ctx, cancel := context.WithTimeout(r.ctx, reqTimeout)
	defer cancel()
	sets, err := r.fetch(ctx, key)
	ttl := channelTTL
	if key == "" {
		ttl = globalTTL
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.loading, key)
	if r.ctx.Err() != nil {
		return
	}
	if err != nil {
		// сбой: прежний набор лучше пустого; повторим через retryTTL
		if old := r.sets[key]; old != nil {
			old.at, old.ttl = r.now(), retryTTL
		} else {
			r.sets[key] = &entry{badges: map[string]Badge{}, at: r.now(), ttl: retryTTL}
		}
		return
	}
	r.sets[key] = &entry{badges: index(sets), at: r.now(), ttl: ttl}
	for len(r.sets) > maxSets {
		oldest, oldestAt := "", r.now().Add(time.Hour)
		for k, e := range r.sets {
			if k != "" && e.at.Before(oldestAt) {
				oldest, oldestAt = k, e.at
			}
		}
		if oldest == "" {
			break
		}
		delete(r.sets, oldest)
	}
}

func index(sets []Set) map[string]Badge {
	m := map[string]Badge{}
	for _, s := range sets {
		if !nameRe.MatchString(s.ID) {
			continue
		}
		for _, v := range s.Versions {
			if !nameRe.MatchString(v.ID) || !urlRe.MatchString(v.URL) {
				continue
			}
			title := v.Title
			if r := []rune(title); len(r) > maxTitle {
				title = string(r[:maxTitle])
			}
			m[s.ID+"/"+v.ID] = Badge{Set: s.ID, Version: v.ID, Title: title, URL: v.URL}
		}
	}
	return m
}

// Resolve подбирает картинки по тегу badges сообщения («subscriber/12,moderator/1»), в том же порядке. Значок канала главнее
// глобального; значок без картинки пропускается. Если набор канала ещё не загружен, остаются глобальные.
func (r *Resolver) Resolve(roomID, tag string) []Badge {
	if tag == "" {
		return nil
	}
	global := r.ensure("")
	var ch *entry
	if roomRe.MatchString(roomID) {
		ch = r.ensure(roomID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Badge
	for _, b := range strings.Split(tag, ",") {
		if b == "" || strings.Count(b, "/") != 1 {
			continue
		}
		if ch != nil {
			if x, ok := ch.badges[b]; ok {
				out = append(out, x)
				continue
			}
		}
		if global != nil {
			if x, ok := global.badges[b]; ok {
				out = append(out, x)
			}
		}
	}
	return out
}
