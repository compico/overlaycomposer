// Package emotes — смайлы сторонних сервисов (7TV, BTTV, FFZ) для сообщений чата.
//
// В тегах Twitch этих смайлов нет, поэтому сервер подгружает наборы (глобальные и канала) с публичных API сервисов и ищет в тексте
// слова с именами смайлов. Адреса картинок строятся здесь из проверенного id на фиксированных хостах: ответ API ссылкой не становится
// (FFZ — исключение, но его ссылка проверяется на хост и путь). Загрузка идёт в фоне: Split никогда не ждёт сеть, и пока набор не
// загружен, слова остаются текстом.
package emotes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Провайдеры (значение Emote.Provider).
const (
	Provider7TV  = "7tv"
	ProviderBTTV = "bttv"
	ProviderFFZ  = "ffz"
)

const (
	channelTTL = 30 * time.Minute // набор канала
	globalTTL  = 6 * time.Hour    // глобальный набор
	retryTTL   = 2 * time.Minute  // после сбоя хотя бы одного сервиса: повторить скоро
	maxSets    = 64               // сколько каналов держим в памяти
	maxBody    = 16 << 20         // предел ответа сервиса
	maxName    = 64
	reqTimeout = 8 * time.Second
)

// ErrNotFound — у сервиса нет такого пользователя или набора (404): это не сбой, у канала просто нет смайлов этого сервиса.
var ErrNotFound = errors.New("emotes: not found")

var (
	idRe   = regexp.MustCompile(`^[A-Za-z0-9]{1,40}$`)
	roomRe = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// Emote — смайл стороннего сервиса.
type Emote struct {
	ID        string
	Name      string // как смайл написан в тексте
	URL       string
	Provider  string
	ZeroWidth bool // рисуется поверх предыдущего смайла
}

// Segment — кусок текста: обычный текст (Text) или смайл (Emote).
type Segment struct {
	Text  string
	Emote *Emote
}

// Getter загружает адрес и возвращает тело ответа; для 404 — ErrNotFound.
type Getter func(ctx context.Context, rawURL string) ([]byte, error)

type entry struct {
	byName map[string]Emote
	at     time.Time
	ttl    time.Duration
}

// Resolver хранит наборы смайлов и режет по ним текст.
type Resolver struct {
	get Getter
	now func() time.Time

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	sets    map[string]*entry // "" — глобальный набор, иначе id канала
	loading map[string]bool
}

// New создаёт Resolver. Глобальные наборы начинают загружаться сразу.
func New(get Getter) *Resolver {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Resolver{get: get, now: time.Now, ctx: ctx, cancel: cancel, sets: map[string]*entry{}, loading: map[string]bool{}}
	r.ensure("")
	return r
}

// Close прекращает загрузку.
func (r *Resolver) Close() { r.cancel() }

// ensure запускает загрузку набора, если его нет или он устарел. Устаревший набор продолжает работать, пока грузится новый.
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
	set, failed := r.fetch(key)
	ttl := channelTTL
	if key == "" {
		ttl = globalTTL
	}
	if failed {
		ttl = retryTTL
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.loading, key)
	if r.ctx.Err() != nil {
		return
	}
	if failed && len(set) == 0 && r.sets[key] != nil {
		// ничего не загрузилось: прежний набор лучше пустого; попробуем снова через retryTTL
		r.sets[key].at, r.sets[key].ttl = r.now(), retryTTL
		return
	}
	r.sets[key] = &entry{byName: set, at: r.now(), ttl: ttl}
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

// fetch загружает набор у всех сервисов. failed — хотя бы один сервис ответил ошибкой (не 404).
func (r *Resolver) fetch(key string) (map[string]Emote, bool) {
	type res struct {
		list []Emote
		err  error
	}
	srcs := []func(context.Context) ([]Emote, error){
		func(c context.Context) ([]Emote, error) { return r.ffz(c, key) },
		func(c context.Context) ([]Emote, error) { return r.bttv(c, key) },
		func(c context.Context) ([]Emote, error) { return r.seventv(c, key) },
	}
	out := make([]res, len(srcs))
	var wg sync.WaitGroup
	for i, f := range srcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.ctx, reqTimeout)
			defer cancel()
			l, err := f(ctx)
			if errors.Is(err, ErrNotFound) {
				l, err = nil, nil
			}
			out[i] = res{l, err}
		}()
	}
	wg.Wait()
	// порядок вставки — приоритет при одинаковом имени: FFZ < BTTV < 7TV
	set := map[string]Emote{}
	failed := false
	for _, o := range out {
		if o.err != nil {
			failed = true
		}
		for _, e := range o.list {
			set[e.Name] = e
		}
	}
	return set, failed
}

// Split режет текст на обычные куски и смайлы. Слово — всё между пробелами. Смайл канала главнее глобального. Если набор ещё
// не загружен, слова остаются текстом.
func (r *Resolver) Split(roomID, text string) []Segment {
	if text == "" {
		return nil
	}
	global := r.ensure("")
	var ch *entry
	if roomRe.MatchString(roomID) {
		ch = r.ensure(roomID)
	}
	r.mu.Lock()
	find := func(word string) (Emote, bool) {
		if ch != nil {
			if e, ok := ch.byName[word]; ok {
				return e, true
			}
		}
		if global != nil {
			if e, ok := global.byName[word]; ok {
				return e, true
			}
		}
		return Emote{}, false
	}
	var segs []Segment
	var pending strings.Builder
	flush := func() {
		if pending.Len() > 0 {
			segs = append(segs, Segment{Text: pending.String()})
			pending.Reset()
		}
	}
	runes := []rune(text)
	for i := 0; i < len(runes); {
		j := i
		sp := unicode.IsSpace(runes[i])
		for j < len(runes) && unicode.IsSpace(runes[j]) == sp {
			j++
		}
		chunk := string(runes[i:j])
		i = j
		if sp {
			pending.WriteString(chunk)
			continue
		}
		if e, ok := find(chunk); ok {
			flush()
			e := e
			segs = append(segs, Segment{Emote: &e})
			continue
		}
		pending.WriteString(chunk)
	}
	r.mu.Unlock()
	flush()
	return segs
}

// HTTPGetter — Getter поверх http.Client: только https и только хосты сервисов, без редиректов, ответ ограничен по размеру.
func HTTPGetter(c *http.Client) Getter {
	if c == nil {
		c = &http.Client{}
	}
	cl := *c
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(ctx context.Context, rawURL string) ([]byte, error) {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme != "https" || !apiHosts[u.Host] {
			return nil, fmt.Errorf("emotes: host not allowed: %s", rawURL)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "OverlayComposer")
		req.Header.Set("Accept", "application/json")
		resp, err := cl.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return nil, ErrNotFound
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("emotes: %s: status %d", u.Host, resp.StatusCode)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if err != nil {
			return nil, err
		}
		if len(b) > maxBody {
			return nil, fmt.Errorf("emotes: %s: response too large", u.Host)
		}
		return b, nil
	}
}

var apiHosts = map[string]bool{"7tv.io": true, "api.betterttv.net": true, "api.frankerfacez.com": true}

// validName — имя смайла, которое может встретиться словом в тексте.
func validName(n string) bool {
	if n == "" || len([]rune(n)) > maxName {
		return false
	}
	return !strings.ContainsFunc(n, unicode.IsSpace)
}
