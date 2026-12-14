package taskloom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/lengzhao/agentkit"
	capsession "github.com/lengzhao/agentkit/cap/session"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

// Continuation: an Agent may end a turn with work left (a progress note, a
// build left running) while its task still waits on it. Nobody else writes, so
// no change wakes it again. After such a turn the task is woken to continue,
// but only while Taskloom still says it waits on the Agent: a delivered result
// waits on the reviewer, a question on whoever was asked, a parent on its
// required subtasks, and none of those is continued. Turns that leave no new
// commit by the Agent back the delay off, and a few of them in a row, or many
// continuations in a row, pause it until someone writes, the task re-enters
// the inbox, or the process restarts.

// maxContinueDelay caps the backed-off delay (or maxBackoffSeconds when larger).
const maxContinueDelay = 30 * time.Minute

// continuation is what the adapter remembers to continue one task.
type continuation struct {
	running bool      // a wake was returned by Receive and its turn has not ended
	due     time.Time // when to check the task again; zero when nothing is scheduled
	mark    int64     // timeline sequence before the current turn: Agent commits after it are progress
	idle    int       // turns in a row that left no new Agent commit
	rounds  int       // continuation wakes in a row
	paused  bool
}

// reset starts continuation over after a wake caused by someone else or by the
// task's facts; seen is the timeline position reported with that wake.
func (c *continuation) reset(seen int64) {
	c.due, c.idle, c.rounds, c.paused = time.Time{}, 0, 0, false
	c.mark = max(c.mark, seen)
}

// turnEnd is one EventTurnEnd as Send saw it.
type turnEnd struct {
	channel           string
	cancelled, failed bool
}

// turnEnded runs on a runner goroutine: it only records the end for Receive.
func (p *Platform) turnEnded(out agentkit.OutboundEvent) {
	if p.cfg.ContinueAfterSeconds < 0 {
		return
	}
	target, ok := rctx.RouteTargetFromRoute(out.Route)
	if !ok || target.ChannelID == "" {
		return
	}
	var d capsession.TurnEndData
	_ = json.Unmarshal(out.Data, &d)
	p.endMu.Lock()
	p.ended = append(p.ended, turnEnd{channel: target.ChannelID, cancelled: d.Cancelled, failed: d.Failed})
	p.endMu.Unlock()
}

// continuations handles the turn ends reported since the last poll, then wakes
// the tasks whose continuation is due.
func (p *Platform) continuations(ctx context.Context) error {
	if p.cfg.ContinueAfterSeconds < 0 {
		return nil
	}
	p.endMu.Lock()
	ended := p.ended
	p.ended = nil
	p.endMu.Unlock()
	for i, e := range ended {
		if err := p.afterTurn(ctx, e); err != nil {
			// Keep the unhandled ends for the next poll.
			p.endMu.Lock()
			p.ended = append(append([]turnEnd(nil), ended[i:]...), p.ended...)
			p.endMu.Unlock()
			return err
		}
	}
	return p.wakeDue(ctx)
}

// afterTurn judges the turn that just ended and schedules the next check.
func (p *Platform) afterTurn(ctx context.Context, e turnEnd) error {
	id := p.taskOf(e.channel)
	if id == "" {
		slog.Warn("taskloom turn end for a task this process did not wake", "channel", e.channel)
		return nil
	}
	c := &p.tasks[id].cont
	c.running = false
	if e.cancelled {
		// Someone stopped the turn: wait for the next ordinary wake.
		c.due = time.Time{}
		return nil
	}
	if c.paused {
		return nil
	}
	_, commits, err := p.api.commitsAfter(ctx, id, c.mark, c.mark == 0)
	if errors.Is(err, errGone) {
		c.due = time.Time{}
		return nil
	}
	if err != nil {
		return err
	}
	progress := false
	for _, cm := range commits {
		c.mark = max(c.mark, cm.Sequence)
		if cm.Author == p.me && advances(cm) {
			progress = true
		}
	}
	if progress && !e.failed {
		c.idle = 0
	} else {
		c.idle++
	}
	if c.idle >= p.cfg.ContinueMaxIdle || c.rounds >= p.cfg.ContinueMaxRounds {
		c.paused, c.due = true, time.Time{}
		slog.Info("taskloom continue paused", "task", id, "idle_turns", c.idle, "rounds", c.rounds)
		return nil
	}
	c.due = p.now().Add(p.continueDelay(c.idle))
	return nil
}

// advances tells whether an Agent commit moves the task on. A bare comment
// does not: a note like "still waiting" every round would otherwise keep a
// blocked task continuing until the round limit. A question, a result, any
// other kind, or a comment carrying files or links does.
func advances(cm commitView) bool {
	return cm.Kind != "comment" || len(cm.Files) > 0 || len(cm.Links) > 0
}

// continueDelay doubles the base delay per idle turn, up to a cap.
func (p *Platform) continueDelay(idle int) time.Duration {
	limit := max(p.maxGap, maxContinueDelay)
	d := time.Duration(p.cfg.ContinueAfterSeconds) * time.Second
	for i := 0; i < idle && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// taskOf maps a turn's channel to a task this process woke. The channel is the
// task ID as event set it; a host that namespaces conversations may prefix it
// ("<scope>-<task>"), so a known task ID at the end also matches.
func (p *Platform) taskOf(channel string) string {
	if _, ok := p.tasks[channel]; ok {
		return channel
	}
	for id := range p.tasks {
		if strings.HasSuffix(channel, "-"+id) || strings.HasSuffix(channel, ":"+id) {
			return id
		}
	}
	return ""
}

// wakeDue wakes the due tasks that still wait on the Agent, with one inbox read.
func (p *Platform) wakeDue(ctx context.Context) error {
	now := p.now()
	var due []string
	for id, st := range p.tasks {
		c := st.cont
		if !c.due.IsZero() && !c.running && !now.Before(c.due) {
			due = append(due, id)
		}
	}
	if len(due) == 0 {
		return nil
	}
	sort.Strings(due)
	inbox, err := p.api.inbox(ctx)
	if err != nil {
		return err
	}
	rows := map[string]pending{}
	for _, it := range inbox {
		if it.ForMe {
			rows[it.TaskID] = it
		}
	}
	for _, id := range due {
		st := p.tasks[id]
		st.cont.due = time.Time{}
		it, ok := rows[id]
		if !ok {
			// Delivered, waiting on someone else, or gone: when it waits on the
			// Agent again, re-entering the inbox wakes it the ordinary way.
			st.waiting = false
			continue
		}
		if p.queuedFor(id) {
			continue
		}
		st.waiting = true
		st.cont.rounds++
		st.cont.mark = max(st.cont.mark, st.seen)
		slog.Info("taskloom continue", "task", id, "round", st.cont.rounds, "idle_turns", st.cont.idle)
		p.queue = append(p.queue, queued{task: id, ev: p.event(id, continueText(it, st.cont.rounds))})
	}
	return nil
}

func (p *Platform) queuedFor(id string) bool {
	for _, q := range p.queue {
		if q.task == id {
			return true
		}
	}
	return false
}

func continueText(it pending, round int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Taskloom] 任务 %s「%s」上一轮执行已结束，但它仍在等你处理（你的角色：%s），且还没有提交结果。这是自动续跑（第 %d 次）。\n", it.TaskID, it.Title, it.NextActor, round)
	fmt.Fprintf(&b, "先 read_task(task_id=%q) 核对你自己写过的进展，以及上一轮留下的后台进程和产物，再做下一步；完成就提交结果。\n", it.TaskID)
	b.WriteString("如果被卡住（等别人的决定、权限、外部服务或别的任务），用 ask 向能解决的人提问，说明卡在哪、需要对方做什么；提问后会等对方回答再继续。\n")
	b.WriteString("如果只是在等自己启动的后台进程跑完、暂时没有事可做，不要写「仍在等待」之类的进展评论，直接调用 finish。只有文字的评论不算进展，连续几轮没有进展会暂停自动续跑，直到有人回复或任务状态变化。")
	return b.String()
}
