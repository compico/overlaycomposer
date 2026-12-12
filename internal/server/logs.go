package server

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofiber/contrib/v3/websocket"
	"github.com/gofiber/fiber/v3"

	"github.com/compico/overlaycomposer/internal/logx"
	"github.com/compico/overlaycomposer/web"
)

const (
	logsWSPing     = 20 * time.Second
	logsWSIdle     = 70 * time.Second
	logsWSWrite    = 10 * time.Second
	logsWSMaxConns = 8
	logsBacklogMax = 2000
)

var logsWSConns atomic.Int32

// logsRoutes: страница /logs и её websocket. Логи могут содержать то, что не нужно сопряжённым устройствам (адреса, ники,
// ответы сайтов), поэтому только с этого компьютера.
func (s *Server) logsRoutes() {
	s.app.Get("/logs", s.localOnly, s.page(web.LogsHTML))
	s.app.Get("/api/logs/ws", s.localOnly, s.logsWSGuard, websocket.New(s.serveLogsWS))
}

func (s *Server) logsWSGuard(c fiber.Ctx) error {
	if !websocket.IsWebSocketUpgrade(c) {
		return fiber.ErrUpgradeRequired
	}
	if !pluginWSOriginOK(c.Get("Origin"), c.Get("Host")) {
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "cross-origin request"})
	}
	if logsWSConns.Load() >= logsWSMaxConns {
		return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"error": "too many connections"})
	}
	return c.Next()
}

type logsFrame struct {
	T       string       `json:"t"` // backlog | line
	Entries []logx.Entry `json:"entries,omitempty"`
	Entry   *logx.Entry  `json:"entry,omitempty"`
}

func (s *Server) serveLogsWS(c *websocket.Conn) {
	if logsWSConns.Add(1) > logsWSMaxConns {
		logsWSConns.Add(-1)
		return
	}
	defer logsWSConns.Add(-1)
	backlog, ch, cancel := logx.Hub.Subscribe()
	defer cancel()
	if len(backlog) > logsBacklogMax {
		backlog = backlog[len(backlog)-logsBacklogMax:]
	}

	c.SetReadLimit(512) // клиент ничего не присылает, чтение нужно, чтобы заметить закрытие и pong
	_ = c.SetReadDeadline(time.Now().Add(logsWSIdle))
	c.SetPongHandler(func(string) error { return c.SetReadDeadline(time.Now().Add(logsWSIdle)) })

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // единственный писатель
		defer wg.Done()
		write := func(typ int, b []byte) bool {
			_ = c.SetWriteDeadline(time.Now().Add(logsWSWrite))
			if c.WriteMessage(typ, b) != nil {
				_ = c.Close()
				return false
			}
			return true
		}
		b, _ := json.Marshal(logsFrame{T: "backlog", Entries: backlog})
		if !write(websocket.TextMessage, b) {
			return
		}
		t := time.NewTicker(logsWSPing)
		defer t.Stop()
		for {
			select {
			case e := <-ch:
				b, _ := json.Marshal(logsFrame{T: "line", Entry: &e})
				if !write(websocket.TextMessage, b) {
					return
				}
			case <-t.C:
				if !write(websocket.PingMessage, nil) {
					return
				}
			case <-done:
				return
			}
		}
	}()
	defer func() { close(done); wg.Wait() }()
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
		_ = c.SetReadDeadline(time.Now().Add(logsWSIdle))
	}
}
