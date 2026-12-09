package dream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"dm-server/internal/model"

	"github.com/gogf/gf/v2/frame/g"
	"github.com/gogf/gf/v2/os/gcfg"
	"github.com/gogf/gf/v2/os/glog"
)

func TestOpenRouterDreamTextIsNotLogged(t *testing.T) {
	const prompt = "SYNTHETIC_PROMPT_MARKER"
	const dream = "SYNTHETIC_DREAM_MARKER"
	const echo = "SYNTHETIC_UPSTREAM_MARKER"
	const wantPrompt = prompt + "\n\n用户梦境内容：\n" + dream
	ctx := context.Background()

	adapter, ok := g.Cfg().GetAdapter().(*gcfg.AdapterFile)
	if !ok {
		t.Fatal("expected file config adapter")
	}

	for _, scenario := range []string{"success", "retry", "http_error", "stream_error"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := calls.Add(1)
				var req sOpenRouterRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("decode provider request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" ||
					req.Model != "test-model" || !req.Stream || len(req.Messages) != 1 ||
					req.Messages[0].Role != "user" || req.Messages[0].Content != wantPrompt {
					t.Errorf("provider request was changed: %+v", req)
				}

				switch {
				case scenario == "retry" && attempt == 1:
					http.Error(w, echo+" "+dream, http.StatusTooManyRequests)
				case scenario == "http_error":
					http.Error(w, echo+" "+dream, http.StatusBadRequest)
				case scenario == "stream_error":
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: {\"error\":{\"message\":%q}}\n\n", echo+" "+dream)
				default:
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
				}
			}))
			defer server.Close()

			for key, value := range map[string]any{
				"ai_service": "openrouter",
				"openrouter": map[string]any{"base_url": server.URL, "model": "test-model", "api_key": "synthetic"},
			} {
				previous, err := adapter.Get(ctx, key)
				if err != nil {
					t.Fatalf("read config %s: %v", key, err)
				}
				t.Cleanup(func() { _ = adapter.Set(key, previous) })
				if err := adapter.Set(key, value); err != nil {
					t.Fatalf("set config %s: %v", key, err)
				}
			}

			var logs bytes.Buffer
			oldWriter, oldLevel := glog.GetWriter(), glog.GetLevel()
			glog.SetWriter(&logs)
			if err := glog.SetLevelStr("ALL"); err != nil {
				t.Fatalf("enable debug logs: %v", err)
			}
			t.Cleanup(func() {
				glog.SetWriter(oldWriter)
				glog.SetLevel(oldLevel)
			})

			ch, err := (&sDream{}).analyzeDreamStream(ctx, prompt, dream)
			if err != nil {
				t.Fatalf("start stream: %v", err)
			}
			events := collectEvents(ch)
			switch scenario {
			case "http_error", "stream_error":
				if len(events) != 1 || events[0].Type != model.DreamStreamEventError ||
					!strings.Contains(events[0].Message, echo) {
					t.Fatalf("expected original error event, got %+v", events)
				}
			default:
				if got := eventContent(events); got != "ok" {
					t.Fatalf("unexpected stream content: %q", got)
				}
			}
			wantCalls := int32(1)
			if scenario == "retry" {
				wantCalls = 2
			}
			if got := calls.Load(); got != wantCalls {
				t.Fatalf("provider call count = %d, want %d", got, wantCalls)
			}
			if !strings.Contains(logs.String(), "Request body size:") {
				t.Fatal("expected to capture provider debug logs")
			}
			for _, marker := range []string{prompt, dream, echo} {
				if strings.Contains(logs.String(), marker) {
					t.Errorf("synthetic marker %q was logged", marker)
				}
			}
		})
	}
}
