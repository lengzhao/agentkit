package taskloom

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

type recorded struct {
	method, uri, key, body string
}

// commandServer answers the endpoints /task uses and records every request.
func commandServer(t *testing.T, status int) (*client, *[]recorded) {
	t.Helper()
	var (
		mu   sync.Mutex
		reqs []recorded
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, recorded{r.Method, r.URL.RequestURI(), r.Header.Get("Idempotency-Key"), string(raw)})
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer s" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/v1")
		switch {
		case r.Method == http.MethodGet && path == "/tasks":
			_, _ = io.WriteString(w, `[
				{"Task":{"ID":"T1","Title":"写周报"},"Position":{"Status":"active","State":"ready"},"NextActor":"assignee","ForMe":true},
				{"Task":{"ID":"T2","Title":"整理需求"},"Position":{"Status":"active","State":"executing"},"Assignee":"bot"}]`)
		case r.Method == http.MethodGet && path == "/tasks/T1":
			_, _ = io.WriteString(w, `{"Task":{"ID":"T1","Title":"写周报","Goal":"汇总本周进展","Criteria":"三段","Owner":"alice"},
				"Position":{"Status":"active","State":"ready","Waiting":"等待认领"},"NextActor":"assignee",
				"Questions":[{"Asker":"bot","Body":"按哪个模板？"}],
				"Children":[{"TaskID":"T3","Title":"收集数据","Status":"active","Required":true}],
				"Commits":[{"Author":"alice","Kind":"created","Body":"建任务","Sequence":1},{"Author":"alice","Kind":"message","Body":"周五前","Sequence":2}]}`)
		case r.Method == http.MethodPost && path == "/tasks/T1/commits":
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(srv.Close)
	return newClient(srv.URL+"/v1", "Bearer s", time.Second), &reqs
}

func runTask(t *testing.T, api *client, ctx context.Context, args string) (string, error) {
	t.Helper()
	p := newPlatform(Config{BaseURL: "http://x/v1", PollSeconds: 3, RequestTimeoutSeconds: 1, MaxBackoffSeconds: 3}, api)
	cmds := p.Commands()
	if len(cmds) != 1 || cmds[0].Name() != "task" {
		t.Fatalf("commands = %v", cmds)
	}
	return cmds[0].CommandExec(ctx, args)
}

func TestTaskCommandList(t *testing.T) {
	api, reqs := commandServer(t, 0)
	out, err := runTask(t, api, context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"* T1  写周报  [active/ready]  等待 assignee", "  T2  整理需求  [active/executing]  处理人 bot"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list output missing %q:\n%s", want, out)
		}
	}
	if got := (*reqs)[0].uri; got != "/v1/tasks?limit=50&mine=true" {
		t.Fatalf("list request = %s", got)
	}
	if _, err := runTask(t, api, context.Background(), "list all 周报 本周"); err != nil {
		t.Fatal(err)
	}
	if got := (*reqs)[1].uri; got != "/v1/tasks?limit=50&q=%E5%91%A8%E6%8A%A5+%E6%9C%AC%E5%91%A8" {
		t.Fatalf("list all request = %s", got)
	}
}

func TestTaskCommandShow(t *testing.T) {
	api, _ := commandServer(t, 0)
	out, err := runTask(t, api, context.Background(), "show T1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"T1  写周报", "状态：active/ready（等待认领）", "负责人：alice", "目标：汇总本周进展",
		"验收标准：三段", "待回答问题（bot）：按哪个模板？", "- T3 收集数据（active，必需）", "动态：", "alice（message）：周五前"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show output missing %q:\n%s", want, out)
		}
	}
	if _, err := runTask(t, api, context.Background(), "show T9"); err == nil || !strings.Contains(err.Error(), "无权读取") {
		t.Fatalf("unreadable task err = %v", err)
	}
	if _, err := runTask(t, api, context.Background(), "show"); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("missing id err = %v", err)
	}
}

func TestTaskCommandPostWritesAsAgentWithOperator(t *testing.T) {
	api, reqs := commandServer(t, 0)
	ctx := rctx.ApplyEnvelopeToContext(context.Background(), agentkit.TurnEnvelope{Actor: agentkit.ActorRef{UserID: "u1", Name: "Rock"}})
	out, err := runTask(t, api, ctx, "post T1 请先用模板 A\n再补数据")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "T1") {
		t.Fatalf("post output = %s", out)
	}
	r := (*reqs)[0]
	if r.method != http.MethodPost || r.uri != "/v1/tasks/T1/commits" || !strings.HasPrefix(r.key, "agentkit-task-") {
		t.Fatalf("post request = %+v", r)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(r.body), &body); err != nil {
		t.Fatal(err)
	}
	if want := "请先用模板 A\n再补数据\n\n（由 Rock（u1） 通过 /task 以 Agent 身份代发）"; body["Body"] != want {
		t.Fatalf("body = %q, want %q", body["Body"], want)
	}
	if _, err := runTask(t, api, ctx, "post T1"); err == nil {
		t.Fatal("post without body must fail")
	}
}

// Chat clients often put the body on the line after the task id.
func TestTaskCommandPostBodyOnNextLine(t *testing.T) {
	api, reqs := commandServer(t, 0)
	ctx := rctx.ApplyEnvelopeToContext(context.Background(), agentkit.TurnEnvelope{Actor: agentkit.ActorRef{UserID: "u1"}})
	for _, args := range []string{"post T1\n请先用模板 A", "say T1\t请先用模板 A"} {
		if _, err := runTask(t, api, ctx, args); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
	}
	for i, r := range *reqs {
		if r.uri != "/v1/tasks/T1/commits" {
			t.Fatalf("request %d uri = %s, want task T1", i, r.uri)
		}
		var body map[string]string
		if err := json.Unmarshal([]byte(r.body), &body); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(body["Body"], "请先用模板 A") {
			t.Fatalf("request %d body = %q", i, body["Body"])
		}
	}
}

func TestTaskCommandErrorsAndLogRedaction(t *testing.T) {
	api, _ := commandServer(t, http.StatusConflict)
	if _, err := runTask(t, api, context.Background(), "post T1 hi"); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("conflict err = %v", err)
	}
	bad := newClient(api.base, "Bearer wrong", time.Second)
	if _, err := runTask(t, bad, context.Background(), "list"); err == nil || !strings.Contains(err.Error(), "TASKLOOM_AUTHORIZATION") {
		t.Fatalf("auth err = %v", err)
	}
	if _, err := runTask(t, api, context.Background(), "nope"); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("unknown verb err = %v", err)
	}
	for args, want := range map[string]string{
		"post T1 secret text":  "post T1 <redacted>",
		"say T1 secret text":   "say T1 <redacted>",
		"post T1\nsecret text": "post T1 <redacted>",
		"show T1":              "show T1",
	} {
		if got := (taskCommand{}).SanitizeArgsForLog(args); got != want {
			t.Fatalf("sanitized %q = %q, want %q", args, got, want)
		}
	}
}
