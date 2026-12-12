package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/compico/overlaycomposer/internal/logx"
	"github.com/compico/overlaycomposer/web"
)

// Страница ждёт ровно такие кадры: {"t":"backlog","entries":[…]} и {"t":"line","entry":{…}}.
func TestLogsFrameShape(t *testing.T) {
	b, _ := json.Marshal(logsFrame{T: "backlog", Entries: []logx.Entry{{Seq: 1, Level: "INFO", Line: "a"}}})
	if got := string(b); got != `{"t":"backlog","entries":[{"seq":1,"level":"INFO","line":"a"}]}` {
		t.Fatalf("backlog: %s", got)
	}
	b, _ = json.Marshal(logsFrame{T: "line", Entry: &logx.Entry{Seq: 2, Level: "WARN", Line: "b"}})
	if got := string(b); got != `{"t":"line","entry":{"seq":2,"level":"WARN","line":"b"}}` {
		t.Fatalf("line: %s", got)
	}
}

func TestLogsPageIsEmbedded(t *testing.T) {
	b, err := web.LogsHTML()
	if err != nil || !strings.Contains(string(b), "/api/logs/ws") {
		t.Fatalf("страница логов не встроена: %v", err)
	}
}
