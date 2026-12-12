// Package ocplugin — SDK для автономных (standalone) wasm-плагинов Overlay Composer на Go.
//
// Он прячет ABI (alloc/dealloc, упаковку указателей, JSON-обёртки): плагин регистрирует маршруты и обработчики событий,
// а SDK собирает метаданные для oc_meta и вызывает нужный обработчик.
//
//	func init() {
//		p := ocplugin.New(ocplugin.Meta{ID: "hello", Name: "Hello", Version: "0.1.0", Permissions: []string{ocplugin.PermStorage}})
//		p.GET("/greet", func(c *ocplugin.Ctx) error {
//			return c.JSON(200, map[string]string{"hello": c.Query("name")})
//		})
//	}
//
//	func main() {} // обязателен для сборки reactor, остаётся пустым
//
// Сборка: GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o hello.wasm .
//
// Плагин пассивен: в wasip1 нет потоков, горутины идут только внутри вызова хоста. Фоновая работа — через таймеры
// (SetTimer + OnTimer) и сетевые запросы хоста (Fetch + OnHTTPResponse). Состояние храните в Store/Load, а не в переменных:
// экземпляр может быть пересоздан после сбоя.
package ocplugin

import (
	"encoding/json"
	"fmt"
	"runtime/debug"
	"strings"
	"time"
)

// Разрешения (плагин запрашивает, пользователь выдаёт).
const (
	PermStorage = "storage"
	PermNetHTTP = "net.http"
	// PermNetLocal — Fetch к программе на этом компьютере по адресу из Meta.NetLocal (например, к tosu).
	PermNetLocal = "net.local"
	PermRedeem   = "twitch.redemption"
	PermTimer    = "timer"
	PermPublish  = "events.publish"
	PermChat     = "chat.send" // писать в чат канала от имени бота
	// PermChatCommandRead — получать команды чата («!np …»), перечисленные в Meta.Commands. Весь чат плагину недоступен.
	PermChatCommandRead = "chat.command.read"
	// PermChatRead — получать все сообщения чата канала по умолчанию (OnChatMessage). Весь чат виден плагину целиком, а текст зрителей недоверенный.
	PermChatRead = "chat.read"
	// PermChannel — читать и менять название и категорию канала стримера, искать категории Twitch (GetChannel, UpdateChannel,
	// SearchCategories, TopCategories). Менять канал можно, если стример подключил Twitch с правом channel:manage:broadcast.
	PermChannel = "twitch.channel"
	// PermChatModerate — удалять сообщения, давать timeout и бан в чате канала от имени стримера (DeleteMessage, Timeout, Ban).
	// Нужны права Twitch moderator:manage:chat_messages и moderator:manage:banned_users: после обновления OC стример переподключает Twitch.
	PermChatModerate = "chat.moderate"
	// PermChatAsStreamer — писать в чат канала от имени стримера (SayAsStreamer). Это не бот: сообщение выглядит как написанное самим стримером.
	PermChatAsStreamer = "chat.sendAsStreamer"
	// PermChatAutoMod — видеть сообщения, которые AutoMod Twitch задержал до решения модератора (OnAutoMod), и одобрять или
	// отклонять их (AllowHeld, DenyHeld) от имени стримера. Эти сообщения в обычный чат (OnChatMessage) не попадают.
	PermChatAutoMod = "chat.automod"
	// PermTwitchEvents — видеть события канала: фоллоу, подписки, подарки, продления, биты и входящие рейды (OnChannelEvent). Только чтение.
	PermTwitchEvents = "twitch.events"
)

const (
	apiVersion        = 1 // версия API плагинов по умолчанию; плагин, которому нужно больше, получает её сам (см. apiVersionNeeded)
	apiChatRead       = 2 // версия API, с которой есть права chat.read и chat.moderate и событие chat.message
	eventRedemption   = "twitch.redemption"
	eventChatCommand  = "chat.command"
	eventChatMessage  = "chat.message"
	eventAutoMod      = "chat.automod"
	eventChannel      = "twitch.events"
	eventTimer        = "timer"
	eventHTTPResponse = "http.response"
)

// Meta — описание плагина для oc_meta. Маршруты и подписки SDK добавляет сам по зарегистрированным обработчикам.
type Meta struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	Author      string   `json:"author,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	// NetLocal — программы на этом компьютере, к которым плагин ходит через Fetch (нужно PermNetLocal).
	NetLocal []NetLocalTarget `json:"netLocal,omitempty"`
	// ConfigSchema — описание настроек для формы в интерфейсе (хост его не толкует).
	ConfigSchema map[string]any `json:"configSchema,omitempty"`
	// Widgets — виджеты плагина: HTML лежит в статике (секция oc.assets, её добавляет утилита ocpack), Entry — путь к нему.
	Widgets []Widget `json:"widgets,omitempty"`
	// Settings — путь HTML-страницы настроек в статике (секция oc.assets). Редактор показывает её в окне «Plugins → Settings».
	Settings string `json:"settings,omitempty"`
	// Events — топики, которые плагин публикует через Publish. Публиковать можно только объявленные.
	Events []EventDecl `json:"events,omitempty"`
	// Commands — команды чата без «!» в нижнем регистре, которые плагин хочет получать в OnChatCommand (нужно PermChatCommandRead).
	Commands []string `json:"commands,omitempty"`
	// Actions — действия для панели Deck: нажатие плитки вызывает маршрут плагина с готовым телом (см. Action).
	Actions []Action `json:"actions,omitempty"`
}

// Action — действие плагина для плитки панели Deck. OC вызывает только объявленные действия: Method Path (маршрут плагина,
// по умолчанию POST) с телом Body. Маршрут должен быть зарегистрирован (GET/POST/…) — иначе плагин не запустится.
type Action struct {
	ID     string          `json:"id"`               // a-z, 0-9, _ и -, до 32 символов; уникален в плагине
	Title  string          `json:"title"`            // подпись в редакторе и на плитке по умолчанию
	Icon   string          `json:"icon,omitempty"`   // значок Deck: play, pause, next, ban, scene, home, mic
	Method string          `json:"method,omitempty"` // по умолчанию POST
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body,omitempty"`   // готовое тело запроса: JSON до 1 КиБ
	Danger bool            `json:"danger,omitempty"` // необратимо или заметно зрителям: плитка просит подтверждения
	// ActiveWhen — когда плитка подсвечена: последнее событие топика (объявите его в Meta.Events) удовлетворяет условию.
	ActiveWhen *ActiveWhen `json:"activeWhen,omitempty"`
	// Display — текст на плитке из событий плагина (см. Display).
	Display *Display `json:"display,omitempty"`
}

// Display — текст плитки Deck из последнего события топика (объявите его в Meta.Events): каждое поле Fields (путь «a.b»)
// даёт строку; строка берётся как есть, число — числом, массив строк — через запятую. До 4 полей, строка до 80 символов.
// Первая строка на плитке жирная (например, название трека), остальные обычные (исполнитель).
type Display struct {
	Topic  string   `json:"topic"`
	Fields []string `json:"fields"`
}

// ActiveWhen — условие подсветки плитки Deck по событию плагина. Field — путь «a.b» к полю объекта события (пусто — само значение);
// Equals — скаляр для сравнения (строка, число, bool), например json.RawMessage(`true`); без него подсветка, когда значение «истинно».
type ActiveWhen struct {
	Topic  string          `json:"topic"`
	Field  string          `json:"field,omitempty"`
	Equals json.RawMessage `json:"equals,omitempty"`
}

// NetLocalTarget — адрес программы на этом компьютере: Target — host:port (127.0.0.1, localhost или [::1]).
// Setting — имя строковой настройки, которой пользователь заменяет адрес; Paths — допустимые префиксы пути
// (пусто — любой). Fetch на объявленный адрес идёт по http, без редиректов, ответ до 8 МиБ.
type NetLocalTarget struct {
	Target  string   `json:"target"`
	Setting string   `json:"setting,omitempty"`
	Paths   []string `json:"paths,omitempty"`
	// Streams — websocket-потоки программы, которые хост ретранслирует в события плагина (wasm не вызывается).
	Streams []NetLocalStream `json:"streams,omitempty"`
}

// NetLocalStream — websocket-поток: пока у топика есть подписчики, хост сам подключается к ws://<Target><Path> (без Origin),
// берёт из каждого JSON-кадра поля Fields (имя → путь «a.b.c»), и публикует объект из них в топик Topic (объявите его в Meta.Events).
// MinIntervalMs — не чаще (100..60000, по умолчанию 250): лишние кадры отбрасываются без разбора. Нужно PermNetLocal.
type NetLocalStream struct {
	Path          string            `json:"path"`
	Topic         string            `json:"topic"`
	Fields        map[string]string `json:"fields"`
	MinIntervalMs int               `json:"minIntervalMs,omitempty"`
}

// EventDecl — объявление публикуемого топика: id (`a-z0-9._-`, до 64 символов), название и описание для редакторов.
type EventDecl struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// Widget — виджет плагина, который пользователь добавляет на сцену. Width/Height — размер по умолчанию (0 — 400×300).
type Widget struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Entry  string `json:"entry"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	// Settings — настройки источника на сцене: редактор рисует по ним форму, значения приходят виджету как ?key=value (oc.param).
	Settings []WidgetSetting `json:"settings,omitempty"`
	// Surfaces — где виджет можно показывать: SurfaceOverlay (сцена OBS), SurfaceDashboard (окно управления стримом), SurfaceDeck.
	// Пусто — только сцена. Виджет узнаёт, где он, по info.surface из oc.ready.
	Surfaces []string `json:"surfaces,omitempty"`
}

// Области виджета (Widget.Surfaces).
const (
	SurfaceOverlay   = "overlay"
	SurfaceDashboard = "dashboard"
	SurfaceDeck      = "deck"
)

// WidgetSetting — одна настройка виджета (как в plugin.json HTML-плагинов). Type: string, text, number, range, bool, color,
// font, select (нужны Options). Default должен совпадать со значением по умолчанию в коде виджета.
type WidgetSetting struct {
	Key     string          `json:"key"`
	Label   string          `json:"label"`
	Type    string          `json:"type"`
	Group   string          `json:"group,omitempty"`
	Help    string          `json:"help,omitempty"`
	Default any             `json:"default,omitempty"`
	Options []SettingOption `json:"options,omitempty"`
	Min     *float64        `json:"min,omitempty"`
	Max     *float64        `json:"max,omitempty"`
	Step    *float64        `json:"step,omitempty"`
}

// SettingOption — вариант списка (Type select).
type SettingOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Handler обрабатывает запрос к маршруту. Возвращённая ошибка — это 500 без подробностей наружу (подробности — в лог плагина).
type Handler func(c *Ctx) error

type route struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Handler string `json:"handler"`
}

// Redemption — погашение награды за баллы канала.
type Redemption struct {
	ID          string `json:"id"`
	RewardID    string `json:"rewardId"`
	RewardTitle string `json:"rewardTitle"`
	UserID      string `json:"userId"`
	UserLogin   string `json:"userLogin"`
	UserName    string `json:"userName"`
	Input       string `json:"input"` // текст зрителя: недоверенный
	Status      string `json:"status"`
	RedeemedAt  string `json:"redeemedAt"`
}

// ChatEmote — смайл в тексте сообщения: id и позиции (в символах Unicode, включительно).
type ChatEmote struct {
	ID    string `json:"id"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// ChatPart — кусок текста сообщения: обычный текст (Text) или смайл (Emote) с готовой ссылкой на картинку (URL). Смайлы Twitch
// приходят из тегов сообщения, смайлы 7TV, BTTV и FFZ сервер находит по словам текста (наборы канала и глобальные).
type ChatPart struct {
	Text  string `json:"text,omitempty"`
	Emote string `json:"emote,omitempty"` // id смайла (у Twitch число, у остальных id сервиса)
	Name  string `json:"name,omitempty"`  // как смайл написан в тексте («Kappa»)
	URL   string `json:"url,omitempty"`

	Provider  string `json:"provider,omitempty"`  // пусто — Twitch; "7tv", "bttv" или "ffz"
	ZeroWidth bool   `json:"zeroWidth,omitempty"` // смайл рисуется поверх предыдущего (7TV и BTTV «нулевой ширины»); выводите его так же
}

// Виды ChatNotice.Kind.
const (
	NoticeSub            = "sub"
	NoticeResub          = "resub"
	NoticeSubGift        = "subgift"
	NoticeSubMysteryGift = "submysterygift"
	NoticeRaid           = "raid"
	NoticeWatchStreak    = "watchstreak"
)

// ChatNotice — служебное сообщение чата Twitch (событие notice): подписка, продление, подарок подписки, раздача подписок,
// входящий рейд или серия просмотров (watch streak). Текст зрителя, если он его приложил, лежит в ChatMessage.Text и Parts.
type ChatNotice struct {
	Kind      string `json:"kind"`
	Text      string `json:"text"`                // готовый текст Twitch («X watched 3 consecutive streams»); недоверенный
	Tier      string `json:"tier,omitempty"`      // 1, 2, 3 или prime
	Months    int    `json:"months,omitempty"`    // sub, resub, subgift: месяцев всего
	Streak    int    `json:"streak,omitempty"`    // resub: месяцев подряд, если зритель открыл; watchstreak: стримов подряд
	Count     int    `json:"count,omitempty"`     // submysterygift: сколько подарено; raid: сколько зрителей
	Recipient string `json:"recipient,omitempty"` // subgift: кому подарили
}

// ChatBadge — картинка значка сообщения (подписчик, модератор, VIP, биты…), Title — подпись («12-Month Subscriber»).
type ChatBadge struct {
	Set     string `json:"set"`     // subscriber, moderator, …
	Version string `json:"version"` // у подписчика месяцы
	Title   string `json:"title"`
	URL     string `json:"url"`
}

// ChatMessage — сообщение чата. Текст, ники и всё остальное — данные зрителей: им нельзя доверять.
type ChatMessage struct {
	ID            string      `json:"id"`
	Channel       string      `json:"channel"`
	UserID        string      `json:"userId"`
	Login         string      `json:"login"`
	DisplayName   string      `json:"displayName"`
	Color         string      `json:"color"`
	Text          string      `json:"text"`
	Action        bool        `json:"action"` // /me
	Badges        []string    `json:"badges"` // broadcaster, moderator, subscriber, vip, …
	IsBroadcaster bool        `json:"isBroadcaster"`
	IsMod         bool        `json:"isMod"`
	IsVip         bool        `json:"isVip"`
	IsSub         bool        `json:"isSub"`
	FirstMsg      bool        `json:"firstMsg"`
	Emotes        []ChatEmote `json:"emotes"`
	Parts         []ChatPart  `json:"parts"`                 // Text, нарезанный на обычные куски и смайлы со ссылками: выводите его вместо ручной нарезки по Emotes
	ReplyTo       string      `json:"replyTo,omitempty"`     // id сообщения, на которое это ответ
	BadgeImages   []ChatBadge `json:"badgeImages,omitempty"` // картинки значков в порядке Badges; наборы Twitch подгружаются в фоне, сразу после запуска список может быть пуст
	Notice        *ChatNotice `json:"notice,omitempty"`      // только у события notice
	Timestamp     int64       `json:"timestamp"`             // мс
	FromBot       bool        `json:"fromBot"`               // написано аккаунтом бота OC
}

// ChatEvent — событие чата для плагина с PermChatRead: Event — message (Message), notice (Message с Notice: подписка, рейд, серия
// просмотров; старые плагины, не знающие его, просто пропускают), delete (TargetID — удалённое сообщение
// или Login — все сообщения пользователя), clear (чат очищен целиком или Login — у пользователя) или status (Connected, Error).
type ChatEvent struct {
	Event     string       `json:"event"`
	Channel   string       `json:"channel,omitempty"`
	Message   *ChatMessage `json:"message,omitempty"`
	TargetID  string       `json:"targetId,omitempty"`
	Login     string       `json:"login,omitempty"`
	Connected *bool        `json:"connected,omitempty"`
	Error     string       `json:"error,omitempty"`
}

// AutoModSpan — слово, которое поймал AutoMod (или список блокируемых слов): позиции в тексте, в символах; End не включается.
type AutoModSpan struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// AutoModEvent — событие AutoMod для плагина с PermChatAutoMod. Event — hold (сообщение задержано и ждёт решения: покажите его
// и предложите одобрить или отклонить) или update (решение принято или время вышло: Status — approved, denied или expired; уберите
// сообщение из списка ожидающих). Текст и ники — данные зрителей: им нельзя доверять.
type AutoModEvent struct {
	Event      string        `json:"event"`
	MessageID  string        `json:"messageId"`
	UserID     string        `json:"userId"`
	Login      string        `json:"login"`
	Name       string        `json:"name"`
	Text       string        `json:"text"`
	Reason     string        `json:"reason"`   // automod | blocked_term
	Category   string        `json:"category"` // для automod; для blocked_term пусто
	Level      int           `json:"level"`    // 1..4 для automod, иначе 0
	Boundaries []AutoModSpan `json:"boundaries"`
	HeldAt     time.Time     `json:"heldAt"`
	Status     string        `json:"status,omitempty"`
}

// Виды ChannelEvent.Kind.
const (
	ChannelFollow = "follow"
	ChannelSub    = "sub"   // новая подписка (подаренные приходят как ChannelGift, не по одной)
	ChannelResub  = "resub" // продление с сообщением: Count — месяцев всего
	ChannelGift   = "gift"  // подарены подписки: Count — сколько
	ChannelCheer  = "cheer" // биты: Count — сколько
	ChannelRaid   = "raid"  // входящий рейд: Count — зрителей, ник — канал, откуда пришли
)

// ChannelEvent — событие канала для плагина с PermTwitchEvents. Анонимные подарки и биты приходят с Anonymous=true и пустыми UserID, Login, Name.
// ID уникален для события. Ники и сообщения — данные зрителей: им нельзя доверять.
type ChannelEvent struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	UserID    string    `json:"userId"`
	Login     string    `json:"login"`
	Name      string    `json:"name"`
	Anonymous bool      `json:"anonymous"`
	Tier      string    `json:"tier"` // подписки: 1, 2 или 3
	Count     int       `json:"count"`
	Streak    int       `json:"streak"`  // resub: месяцев подряд, если зритель его открыл
	Message   string    `json:"message"` // resub и cheer: сообщение зрителя
	At        time.Time `json:"at"`
}

// ChatCommand — команда зрителя в чате («!np арг1 арг2»). Приходит только для команд из Meta.Commands.
type ChatCommand struct {
	Command       string   `json:"command"` // «np» для «!np»: без «!», в нижнем регистре
	Args          []string `json:"args"`    // слова после команды (разделитель — пробел), регистр сохранён; недоверенный текст
	Channel       string   `json:"channel"`
	UserID        string   `json:"userId"`
	User          string   `json:"user"` // ник (login)
	DisplayName   string   `json:"displayName"`
	MessageID     string   `json:"messageId"` // id сообщения в Twitch: для ответа реплаем (SayReply)
	IsBroadcaster bool     `json:"isBroadcaster"`
	IsMod         bool     `json:"isMod"`
	IsVip         bool     `json:"isVip"`
	IsSub         bool     `json:"isSub"`
	Timestamp     int64    `json:"timestamp"` // мс
}

// HTTPResponse — ответ на Fetch. Error непустой, если запрос не удался (тогда Status == 0).
type HTTPResponse struct {
	ID     string `json:"id"`
	Status int    `json:"status"`
	Body   string `json:"body"`
	Error  string `json:"error"`
}

// Plugin — регистрация маршрутов и обработчиков. В одном .wasm один плагин.
type Plugin struct {
	meta      Meta
	routes    []route
	handlers  map[string]Handler
	onInit    func() error
	onRedeem  func(Redemption)
	onCmd     func(ChatCommand)
	onChat    func(ChatEvent)
	onAutoMod func(AutoModEvent)
	onChannel func(ChannelEvent)
	timers    map[string]func()
	fetches   map[string]func(HTTPResponse)
	config    json.RawMessage
}

var current *Plugin

// New создаёт плагин и делает его текущим. Вызывать один раз, из init().
func New(m Meta) *Plugin {
	if current != nil {
		panic("ocplugin: New is called twice: one .wasm contains one plugin")
	}
	current = &Plugin{meta: m, handlers: map[string]Handler{}, timers: map[string]func(){}, fetches: map[string]func(HTTPResponse){}, config: json.RawMessage(`{}`)}
	return current
}

func (p *Plugin) handle(method, path string, h Handler) {
	if h == nil || !strings.HasPrefix(path, "/") {
		panic(fmt.Sprintf("ocplugin: route %s %q: path must start with '/' and handler must not be nil", method, path))
	}
	for _, r := range p.routes {
		if r.Method == method && r.Path == path {
			panic(fmt.Sprintf("ocplugin: route %s %s is registered twice", method, path))
		}
	}
	name := fmt.Sprintf("h%d", len(p.routes))
	p.routes = append(p.routes, route{Method: method, Path: path, Handler: name})
	p.handlers[name] = h
}

// Маршруты доступны как /plugins/<id>/api<path>. Обработчик должен отвечать сразу: долгая работа — через события.
func (p *Plugin) GET(path string, h Handler)    { p.handle("GET", path, h) }
func (p *Plugin) POST(path string, h Handler)   { p.handle("POST", path, h) }
func (p *Plugin) PUT(path string, h Handler)    { p.handle("PUT", path, h) }
func (p *Plugin) PATCH(path string, h Handler)  { p.handle("PATCH", path, h) }
func (p *Plugin) DELETE(path string, h Handler) { p.handle("DELETE", path, h) }

// OnInit вызывается при каждом запуске экземпляра (в том числе после сбоя): здесь просят таймеры.
// Ошибка останавливает запуск плагина, текст попадёт в его состояние.
func (p *Plugin) OnInit(f func() error) { p.onInit = f }

// OnRedemption принимает погашения наград. Нужны разрешение PermRedeem в Meta и его выдача пользователем.
func (p *Plugin) OnRedemption(f func(Redemption)) { p.onRedeem = f }

// OnChatCommand принимает команды чата. Нужны Meta.Commands (какие именно), разрешение PermChatCommandRead и его выдача пользователем.
func (p *Plugin) OnChatCommand(f func(ChatCommand)) { p.onCmd = f }

// OnChatMessage принимает все события чата канала по умолчанию: сообщения, удаления, очистку и состояние связи.
// Нужны разрешение PermChatRead и его выдача пользователем. Сообщения самого бота тоже приходят (ChatMessage.FromBot).
func (p *Plugin) OnChatMessage(f func(ChatEvent)) { p.onChat = f }

// OnAutoMod принимает сообщения, которые AutoMod задержал (Event "hold"), и решения по ним (Event "update").
// Нужны разрешение PermChatAutoMod и его выдача пользователем, а Twitch-аккаунту стримера — право moderator:manage:automod
// (приложение попросит переподключить аккаунт само). В OnChatMessage такие сообщения не приходят.
func (p *Plugin) OnAutoMod(f func(AutoModEvent)) { p.onAutoMod = f }

// OnChannelEvent принимает события канала: фоллоу, подписки, подарки, продления, биты и входящие рейды. Нужны разрешение PermTwitchEvents
// и его выдача пользователем; Twitch-аккаунту стримера — права на чтение фоллоу, подписок и битсов (приложение попросит переподключить
// аккаунт само). Недоступные виды (канал не аффилиат, права не выданы) просто не приходят.
func (p *Plugin) OnChannelEvent(f func(ChannelEvent)) { p.onChannel = f }

// OnTimer вызывается, когда сработал таймер с этим id (см. SetTimer). Нужно разрешение PermTimer.
func (p *Plugin) OnTimer(id string, f func()) { p.timers[id] = f }

// OnHTTPResponse принимает ответ на Fetch с этим id. Нужно разрешение PermNetHTTP (или PermNetLocal для адреса из Meta.NetLocal).
func (p *Plugin) OnHTTPResponse(id string, f func(HTTPResponse)) { p.fetches[id] = f }

// Config разбирает настройки, которые пользователь задал для плагина (доступны с OnInit).
func (p *Plugin) Config(v any) error { return json.Unmarshal(p.config, v) }

type metaOut struct {
	Meta
	APIVersion    int      `json:"apiVersion"`
	Routes        []route  `json:"routes,omitempty"`
	Subscriptions []string `json:"subscriptions,omitempty"`
}

// apiVersionNeeded — какая версия API плагинов нужна этому плагину: хост старее отклонит его с просьбой обновить приложение.
func (p *Plugin) apiVersionNeeded() int {
	v := apiVersion
	needsChat := p.onChat != nil || p.onAutoMod != nil || p.onChannel != nil
	for _, perm := range p.meta.Permissions {
		needsChat = needsChat || perm == PermChatRead || perm == PermChatModerate || perm == PermChannel || perm == PermChatAsStreamer || perm == PermChatAutoMod || perm == PermTwitchEvents
	}
	if needsChat && v < apiChatRead {
		v = apiChatRead
	}
	return v
}

func (p *Plugin) metaJSON() []byte {
	out := metaOut{Meta: p.meta, APIVersion: p.apiVersionNeeded(), Routes: p.routes}
	if p.onRedeem != nil {
		out.Subscriptions = append(out.Subscriptions, eventRedemption)
	}
	if p.onCmd != nil {
		out.Subscriptions = append(out.Subscriptions, eventChatCommand)
	}
	if p.onChat != nil {
		out.Subscriptions = append(out.Subscriptions, eventChatMessage)
	}
	if p.onAutoMod != nil {
		out.Subscriptions = append(out.Subscriptions, eventAutoMod)
	}
	if p.onChannel != nil {
		out.Subscriptions = append(out.Subscriptions, eventChannel)
	}
	b, _ := json.Marshal(out)
	return b
}

// init вызывается из oc_init({apiVersion, config}).
func (p *Plugin) init(arg []byte) {
	var in struct {
		Config json.RawMessage `json:"config"`
	}
	if json.Unmarshal(arg, &in) == nil && len(in.Config) > 0 {
		p.config = in.Config
	}
	if p.onInit != nil {
		if err := p.onInit(); err != nil {
			panic("ocplugin: OnInit: " + err.Error()) // trap: хост покажет причину и пометит плагин как failed
		}
	}
}

// dispatch вызывается из oc_call: обработчик маршрута (h0, h1, …) или on_event. Возвращает JSON ответа (nil — пусто).
func (p *Plugin) dispatch(name string, arg []byte) []byte {
	if name == "on_event" {
		p.onEvent(arg)
		return nil
	}
	h := p.handlers[name]
	if h == nil {
		return respond(404, map[string]string{"error": "unknown handler"})
	}
	var req struct {
		Method string            `json:"method"`
		Path   string            `json:"path"`
		Query  map[string]string `json:"query"`
		Body   json.RawMessage   `json:"body"`
	}
	if err := json.Unmarshal(arg, &req); err != nil {
		return respond(400, map[string]string{"error": "bad request"})
	}
	c := &Ctx{Method: req.Method, Path: req.Path, query: req.Query}
	if b := strings.TrimSpace(string(req.Body)); b != "" && b != "null" {
		c.body = req.Body
	}
	if err := safely("route "+req.Method+" "+req.Path, func() error { return h(c) }); err != nil {
		Error("handler failed", "route", req.Method+" "+req.Path, "err", err.Error())
		return respond(500, map[string]string{"error": "internal error"})
	}
	if c.status == 0 {
		return respond(204, nil)
	}
	return respond(c.status, c.respBody)
}

func (p *Plugin) onEvent(arg []byte) {
	var ev struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(arg, &ev) != nil {
		return
	}
	run := func(f func()) {
		_ = safely("event "+ev.Type, func() error { f(); return nil })
	}
	switch ev.Type {
	case eventRedemption:
		var r Redemption
		if p.onRedeem != nil && json.Unmarshal(ev.Data, &r) == nil {
			run(func() { p.onRedeem(r) })
		}
	case eventChatCommand:
		var c ChatCommand
		if p.onCmd != nil && json.Unmarshal(ev.Data, &c) == nil {
			run(func() { p.onCmd(c) })
		}
	case eventChatMessage:
		var c ChatEvent
		if p.onChat != nil && json.Unmarshal(ev.Data, &c) == nil {
			run(func() { p.onChat(c) })
		}
	case eventAutoMod:
		var a AutoModEvent
		if p.onAutoMod != nil && json.Unmarshal(ev.Data, &a) == nil {
			run(func() { p.onAutoMod(a) })
		}
	case eventChannel:
		var c ChannelEvent
		if p.onChannel != nil && json.Unmarshal(ev.Data, &c) == nil {
			run(func() { p.onChannel(c) })
		}
	case eventTimer:
		var t struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(ev.Data, &t) == nil && p.timers[t.ID] != nil {
			run(p.timers[t.ID])
		}
	case eventHTTPResponse:
		var r HTTPResponse
		if json.Unmarshal(ev.Data, &r) == nil && p.fetches[r.ID] != nil {
			run(func() { p.fetches[r.ID](r) })
		}
	}
}

// safely вызывает f и превращает панику в ошибку (с трассировкой в лог): падение обработчика не должно ронять экземпляр.
func safely(what string, f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			Error("panic", "in", what, "value", fmt.Sprint(r), "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return f()
}

func respond(status int, body any) []byte {
	var raw json.RawMessage
	switch b := body.(type) {
	case nil:
	case json.RawMessage:
		raw = b
	default:
		raw, _ = json.Marshal(b)
	}
	out, _ := json.Marshal(struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body,omitempty"`
	}{status, raw})
	return out
}
