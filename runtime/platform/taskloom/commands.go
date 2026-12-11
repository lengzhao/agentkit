package taskloom

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

// listLimit bounds one /task list page; Taskloom allows up to 200.
const listLimit = 50

// showCommits is how many of the newest timeline commits /task show prints.
const showCommits = 10

const taskUsage = "usage: /task [list [all] [关键词…] | show <task_id> | post <task_id> <内容>]"

// Commands contributes /task, the operator's view of the Agent's Taskloom
// work. It uses the Agent's own credential, so it sees what the Agent may see
// and a post is written as the Agent; restrict it with commands.adminOnly
// where a chat is shared.
func (p *Platform) Commands() []agentkit.Command {
	return []agentkit.Command{taskCommand{api: p.api}}
}

type taskCommand struct{ api *client }

func (taskCommand) Name() string  { return "task" }
func (taskCommand) Alias() string { return "" }
func (taskCommand) Description() string {
	return "list or show this Agent's Taskloom tasks, or post a message to one as the Agent"
}

// SanitizeArgsForLog keeps a posted message body out of command logs.
func (taskCommand) SanitizeArgsForLog(args string) string {
	f := strings.Fields(args)
	if len(f) > 2 && (f[0] == "post" || f[0] == "say") {
		return f[0] + " " + f[1] + " <redacted>"
	}
	return args
}

func (c taskCommand) CommandExec(ctx context.Context, args string) (string, error) {
	args = strings.TrimSpace(args)
	verb, rest := cutSpace(args)
	switch verb {
	case "", "list", "ls":
		mine := true
		if w, tail := cutSpace(rest); w == "all" {
			mine, rest = false, tail
		}
		return c.list(ctx, mine, rest)
	case "show", "get":
		if rest == "" || strings.ContainsAny(rest, " \t\n") {
			return "", errors.New("usage: /task show <task_id>")
		}
		return c.show(ctx, rest)
	case "post", "say":
		id, body := cutSpace(rest)
		if id == "" || body == "" {
			return "", errors.New("usage: /task post <task_id> <内容>")
		}
		return c.post(ctx, id, body)
	default:
		return "", errors.New(taskUsage)
	}
}

// cutSpace splits s at its first whitespace rune (space, tab or newline: chat
// clients often put the body on the next line) and trims the remainder.
func cutSpace(s string) (head, tail string) {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, unicode.IsSpace)
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimSpace(s[i:])
}

func (c taskCommand) list(ctx context.Context, mine bool, query string) (string, error) {
	rows, err := c.api.listTasks(ctx, mine, query, listLimit)
	if err != nil {
		return "", explain(err)
	}
	if len(rows) == 0 {
		if mine {
			return "没有分配给这个 Agent 的任务。用 /task list all 查看它可读的全部任务。", nil
		}
		return "没有可读的任务。", nil
	}
	var b strings.Builder
	for _, r := range rows {
		mark := " "
		if r.ForMe {
			mark = "*"
		}
		fmt.Fprintf(&b, "%s %s  %s  [%s]", mark, r.Task.ID, truncate(r.Task.Title, 60), state(r.Position.Status, r.Position.State))
		if r.Assignee != "" {
			fmt.Fprintf(&b, "  处理人 %s", r.Assignee)
		}
		if r.NextActor != "" {
			fmt.Fprintf(&b, "  等待 %s", r.NextActor)
		}
		b.WriteByte('\n')
	}
	if len(rows) == listLimit {
		fmt.Fprintf(&b, "（只显示前 %d 条，可加关键词缩小范围）\n", listLimit)
	}
	b.WriteString("* 表示正在等这个 Agent 处理；/task show <task_id> 查看详情。")
	return b.String(), nil
}

func (c taskCommand) show(ctx context.Context, id string) (string, error) {
	v, err := c.api.task(ctx, id)
	if err != nil {
		return "", explain(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n", v.Task.ID, v.Task.Title)
	fmt.Fprintf(&b, "状态：%s", state(v.Position.Status, v.Position.State))
	if v.Position.Waiting != "" {
		fmt.Fprintf(&b, "（%s）", v.Position.Waiting)
	}
	b.WriteByte('\n')
	fmt.Fprintf(&b, "负责人：%s", v.Task.Owner)
	if v.Assignee != "" {
		fmt.Fprintf(&b, "  处理人：%s", v.Assignee)
	}
	if v.NextActor != "" {
		fmt.Fprintf(&b, "  等待：%s", v.NextActor)
	}
	b.WriteByte('\n')
	if g := strings.TrimSpace(v.Task.Goal); g != "" {
		fmt.Fprintf(&b, "目标：%s\n", truncate(g, 800))
	}
	if cr := strings.TrimSpace(v.Task.Criteria); cr != "" {
		fmt.Fprintf(&b, "验收标准：%s\n", truncate(cr, 800))
	}
	for _, q := range v.Questions {
		fmt.Fprintf(&b, "待回答问题（%s）：%s\n", q.Asker, truncate(strings.TrimSpace(q.Body), 300))
	}
	if len(v.Children) > 0 {
		b.WriteString("子任务：\n")
		for _, ch := range v.Children {
			req := ""
			if ch.Required {
				req = "，必需"
			}
			fmt.Fprintf(&b, "- %s %s（%s%s）\n", ch.TaskID, truncate(ch.Title, 60), ch.Status, req)
		}
	}
	commits := v.Commits
	if len(commits) > showCommits {
		commits = commits[len(commits)-showCommits:]
	}
	if len(commits) > 0 {
		if len(commits) < len(v.Commits) || v.Earlier {
			fmt.Fprintf(&b, "最近 %d 条动态：\n", len(commits))
		} else {
			b.WriteString("动态：\n")
		}
		for _, cm := range commits {
			at := ""
			if !cm.CreatedAt.IsZero() {
				at = cm.CreatedAt.Local().Format("01-02 15:04") + " "
			}
			fmt.Fprintf(&b, "- %s%s（%s）：%s\n", at, cm.Author, cm.Kind, truncate(strings.TrimSpace(cm.Body), 300))
		}
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// post appends the operator's message to the timeline as the Agent. The
// Agent's own commits do not wake it, so a post never starts a turn; the
// operator is named in the body because the author is the Agent.
func (c taskCommand) post(ctx context.Context, id, body string) (string, error) {
	if op := operator(ctx); op != "" {
		body += "\n\n（由 " + op + " 通过 /task 以 Agent 身份代发）"
	}
	key, err := idempotencyKey()
	if err != nil {
		return "", err
	}
	if err := c.api.comment(ctx, id, body, key); err != nil {
		return "", explain(err)
	}
	return fmt.Sprintf("已以 Agent 身份在任务 %s 留言。", id), nil
}

func operator(ctx context.Context) string {
	env := rctx.EnvelopeFromContext(ctx)
	name := strings.TrimSpace(env.Actor.Name)
	uid := strings.TrimSpace(rctx.UserIDFromContext(ctx))
	switch {
	case name != "" && uid != "" && name != uid:
		return name + "（" + uid + "）"
	case name != "":
		return name
	default:
		return uid
	}
}

func idempotencyKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "agentkit-task-" + hex.EncodeToString(b[:]), nil
}

func state(status, step string) string {
	switch {
	case status != "" && step != "" && status != step:
		return status + "/" + step
	case status != "":
		return status
	default:
		return step
	}
}

// explain turns client errors into what the operator can act on.
func explain(err error) error {
	switch {
	case errors.Is(err, errAuth):
		return errors.New("Taskloom 拒绝了这个 Agent 的凭据，请检查 TASKLOOM_AUTHORIZATION")
	case errors.Is(err, errGone):
		return errors.New("任务不存在，或这个 Agent 无权读取")
	}
	return err
}
