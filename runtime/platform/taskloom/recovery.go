package taskloom

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/lengzhao/agentkit/cap/ingress"
	rtingress "github.com/lengzhao/agentkit/runtime/ingress"
)

// One record per task, scoped by API, installation, tenant and authenticated
// subject. No credentials, prompts or tool output are written to the journal.
type workState struct {
	Sequence      int64
	FirstWakeSent bool  `json:",omitempty"`
	LastCommit    int64 `json:",omitempty"`
	// Do not redeliver the same reminder after a second crash. Old journals
	// predate this field and may contain a reminder that was silently skipped.
	InterruptedAt int64 `json:",omitempty"`
	Status        string
	// Business wait and an unconfirmed local execution can coexist.
	Waiting        bool
	ReadyAfterStop bool
	Retries        int
	Reminded       bool
	Continuations  int
	Due, Updated   time.Time
}
type journalPage struct {
	Cursor string
	Tasks  map[string]workState
}

func (p *Platform) routeChange(x change) {
	if x.TaskID == "" || x.Action == "" {
		return
	}
	id := x.TaskID
	// Wider project visibility includes control events for other actors.
	// Only a server ready action can create local work.
	switch x.Action {
	case "ready":
	case "stop", "update":
		if p.tasks[id] == nil {
			return
		}
	default:
		return
	}
	st := p.state(id)
	if x.Sequence <= st.work.Sequence {
		return
	}
	st.work.Sequence = x.Sequence
	st.work.Updated = p.now()
	w := &st.work
	// A handler opening an execution is progress, not a new instruction.
	if x.Action == "update" && x.Reason == "execution.open" {
		return
	}
	if x.Action == "ready" || x.Action == "stop" {
		w.Waiting = false
	} else if x.Action == "update" && x.Reason == "task.wait" {
		w.Waiting = true
	}
	if w.Status == "interrupted" {
		if x.Kind == "task.reminder" && x.Action == "ready" {
			w.resumeReminder()
			slog.Info("taskloom resuming interrupted task on reminder", "task", id, "sequence", x.Sequence)
		}
		return
	}
	if w.Status == "stopping" {
		// Keep the one outstanding stop until the runner acknowledges termination.
		if x.Action == "ready" {
			w.ReadyAfterStop = true
		} else if x.Action == "stop" || w.Waiting {
			w.ReadyAfterStop = false
		}
		return
	}
	switch x.Action {
	case "stop":
		p.queue = slices.DeleteFunc(p.queue, func(q queued) bool { return q.task == id })
		if st.work.Status == "running" {
			ev := rtingress.WithEventDelivery(p.event(id, "/stop"), ingress.EventDelivery{Type: "task.stop", ExplicitAgent: p.cfg.AgentID != ""})
			p.queue = append(p.queue, queued{control: true, task: id, ev: ev})
			w.Status = "stopping"
		} else {
			w.Status = "stopped"
		}
		st.work.Due = time.Time{}
	case "ready", "update":
		if w.Status == "failed" || w.Status == "retry" {
			return
		}
		if x.Action == "update" && x.Reason == "task.wait" && st.work.Status != "running" {
			p.queue = slices.DeleteFunc(p.queue, func(q queued) bool { return q.task == id && !q.control })
			st.work.Status = "waiting"
			st.work.Due = time.Time{}
		}
		if x.Action == "update" && st.work.Status != "running" {
			return
		}
		text := fmt.Sprintf("[Taskloom] 任务 %s，事件 %s，事件序号 %d。", id, x.Reason, x.Sequence)
		ev := p.event(id, text)
		ev = rtingress.WithEventDelivery(ev, ingress.EventDelivery{Type: "task." + x.Action, ID: fmt.Sprint(x.Sequence), ExplicitAgent: p.cfg.AgentID != ""})
		if x.Action == "ready" {
			status := "queued"
			if st.work.Status == "running" {
				status = "running"
			}
			w.Status = status
			w.Due = time.Time{}
			if status == "queued" {
				w.Retries = 0
				w.Reminded = false
				w.Continuations = 0
			}
		}
		// Collapse outstanding updates; the recipient re-reads the whole task.
		for j, q := range p.queue {
			if q.task == id && !q.control {
				p.queue[j].ev = ev
				p.queue[j].delta = true
				return
			}
		}
		p.queue = append(p.queue, queued{task: id, ev: ev, delta: true, control: x.Action == "update"})
	}
}

func (w *workState) interrupt(now time.Time) {
	w.Status = "interrupted"
	w.InterruptedAt = w.Sequence
	w.ReadyAfterStop = false
	w.Updated = now
}

func (w *workState) resumeReminder() {
	w.Status = "retry"
	w.Retries, w.Continuations = 0, 0
	w.Reminded, w.Waiting = false, false
	w.Due = time.Time{}
}

// Apply a terminal event to either a durable snapshot or the receive loop's
// live state. No network access is needed to record the outcome.
func (w *workState) finish(end turnEnd, poll time.Duration, continueAfter int) {
	now := end.at
	if w.Status == "stopping" {
		if !end.confirmed {
			return
		}

		w.Status = "stopped"
		w.Updated = now
		if w.ReadyAfterStop {
			w.ReadyAfterStop = false
			w.Status = "retry"
			w.Due = now
		}
		return
	}
	if w.Status == "retry" && (end.permanent || end.cancelled) {
		w.Status = "failed"
		if end.cancelled {
			w.Status = "stopped"
		}
		w.Due = time.Time{}
		w.Updated = now
		return
	}
	if w.Status != "running" && !(w.Status == "checking" && end.failed) {
		return
	}
	w.Updated = now
	switch {
	case end.shutdown:
		w.interrupt(now)
	case end.cancelled:
		w.Status = "stopped"
	case end.permanent:
		w.Status = "failed"
	case end.failed:
		delays := [...]time.Duration{10 * time.Second, time.Minute, 5 * time.Minute}
		if w.Retries >= len(delays) {
			w.Status = "failed"
			return
		}
		w.Status = "retry"
		w.Due = now.Add(delays[w.Retries])
		w.Retries++
	default:
		// The runner can still report an error after the lifecycle end.
		// Keep the failure budget until this check actually matures.
		w.Status = "checking"
		w.Due = now.Add(poll)
		if w.Reminded && w.Continuations < 2 && continueAfter > 0 {
			w.Due = now.Add(time.Duration(continueAfter) * time.Second * time.Duration(w.Continuations+1))
		}
	}
}

// After the close-out request, allow two delayed attempts for work still
// assigned to us. Transport failures have a separate budget. Recheck ForMe before
// any delivery so submissions, waits and reassignments win races.
func (p *Platform) recoverEnds(ctx context.Context) error {
	p.endMu.Lock()
	ends := p.ended
	p.ended = nil
	p.endMu.Unlock()
	now := p.now()
	for _, end := range ends {
		id := taskOf(p.tasks, end.channel)
		if id == "" {
			continue
		}
		st := p.state(id)
		w := &st.work
		if w.Status == "stopping" && end.confirmed {
			p.queue = slices.DeleteFunc(p.queue, func(q queued) bool { return q.task == id && q.control })
		}
		w.finish(end, p.poll, p.cfg.ContinueAfterSeconds)
	}
	var ids []string
	for id, st := range p.tasks {
		w := st.work
		if (w.Status == "retry" || w.Status == "checking") && !now.Before(w.Due) {
			ids = append(ids, id)
		}
	}
	if p.journal != "" {
		for id, st := range p.tasks {
			w := &st.work
			switch w.Status {
			case "interrupted", "failed", "unfinished":
			default:
				continue
			}
			// Manual recovery still binds to this exact journal entry.
			file := fmt.Sprintf("%s.%x.retry", p.journal, sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%d", id, w.Sequence, w.Updated.UnixNano()))))
			if _, err := os.Stat(file); err == nil {
				w.Status = "retry"
				w.Retries = 0
				w.Reminded = false
				w.Continuations = 0
				w.Due = now
				ids = append(ids, id)
				slog.Info("taskloom operator requested recovery", "task", id)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	sort.Strings(ids)
	inbox, err := p.api.inbox(ctx)
	if err != nil {
		return err
	}
	ready := map[string]bool{}
	for _, it := range inbox {
		ready[it.TaskID] = it.ForMe
	}
	for _, id := range ids {
		st := p.state(id)
		w := &st.work
		w.Due = time.Time{}
		w.Updated = now
		if w.Status == "checking" {
			w.Retries = 0
		}
		if !ready[id] {
			// /tasks?mine=true excludes explicit waits. Read the authoritative
			// detail only when this execution leaves the inbox.
			detail, err := p.api.task(ctx, id)
			if err != nil && !errors.Is(err, errGone) {
				return err
			}
			st.waiting = false
			w.Waiting = detail.Wait != nil
			w.Status = "idle"
			if w.Waiting {
				w.Status = "waiting"
			}
			continue
		}
		w.Waiting = false
		text := "上次执行异常，核对执行结果后再继续，避免重复操作。"
		if w.Status == "checking" {
			if w.Continuations >= 2 || p.cfg.ContinueAfterSeconds < 0 {
				w.Status = "unfinished"
				continue
			}
			if w.Reminded {
				w.Continuations++
				text = "任务仍需你处理，请核对上轮操作和子代理状态，确认安全后继续实际工作，避免重复执行。"
			} else {
				w.Reminded = true
				text = "收尾提醒：请核对已有工作，避免重复执行，有可推进的工作就继续。"
			}
			text += "完成用 submit_result，等待依赖用 wait，需要回答用 ask。"
		}
		w.Status = "queued"
		if !p.queuedFor(id) {
			p.queue = append(p.queue, queued{task: id, ev: p.event(id, fmt.Sprintf("[Taskloom] 任务 %s，先 read_task。%s", id, text))})
		}
	}
	return nil
}

func (p *Platform) checkpoint(ctx context.Context, cursor string) error {
	if err := p.recoverEnds(ctx); err != nil {
		if saveErr := p.persist(); saveErr != nil {
			return saveErr
		}
		return err
	}
	old := p.cursor
	p.cursor = cursor
	if err := p.persist(); err != nil {
		p.cursor = old
		return err
	}
	return nil
}

func (p *Platform) persist() error {
	p.endMu.Lock()
	defer p.endMu.Unlock()
	if p.journal == "" {
		return nil
	}
	page := journalPage{p.cursor, map[string]workState{}}
	for id, s := range p.tasks {
		page.Tasks[id] = s.work
	}
	// A Send may have completed between draining ends and checkpointing.
	for _, end := range p.ended {
		p.finishSnapshot(&page, end)
	}
	return p.savePage(page)
}

func (p *Platform) finishSnapshot(page *journalPage, end turnEnd) {
	id := taskOf(page.Tasks, end.channel)
	if id == "" {
		return
	}
	w := page.Tasks[id]
	w.finish(end, p.poll, p.cfg.ContinueAfterSeconds)
	page.Tasks[id] = w
}

// Caller holds endMu, including across the atomic replace.
func (p *Platform) savePage(page journalPage) error {
	b, err := json.Marshal(page)
	if err != nil {
		return err
	}
	if string(b) == p.lastWrite {
		return nil
	}
	dir := filepath.Dir(p.journal)
	f, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), p.journal); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err = d.Sync(); err != nil {
		return err
	}
	p.lastWrite = string(b)
	return nil
}

func (p *Platform) restore(ctx context.Context, v viewer) (bool, error) {
	if err := os.MkdirAll(p.cfg.StateDir, 0700); err != nil {
		return false, err
	}
	scope := p.accountScope(v)
	path := filepath.Join(p.cfg.StateDir, scope+".json")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		p.journal = path
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var page journalPage
	if err = json.Unmarshal(b, &page); err != nil {
		return false, err
	}
	if page.Cursor == "" {
		return false, fmt.Errorf("missing taskloom journal cursor")
	}
	inbox, err := p.api.inbox(ctx)
	if err != nil {
		return false, err
	}
	ready := map[string]bool{}
	for _, it := range inbox {
		ready[it.TaskID] = it.ForMe
	}
	// The old consumer advanced the cursor even when it dropped a reminder
	// for interrupted work. Ask the server to re-authorize that exact event.
	// Never rewind the shared cursor or infer readiness from the journal.
	for id, w := range page.Tasks {
		if w.Status != "interrupted" || !ready[id] || w.Sequence <= w.InterruptedAt {
			continue
		}
		prior, err := p.api.changes(ctx, strconv.FormatInt(w.Sequence-1, 10))
		if err != nil && !errors.Is(err, errBadCursor) {
			return false, err
		}
		for _, x := range prior.Changes {
			if x.TaskID == id && x.Sequence == w.Sequence && x.Kind == "task.reminder" && x.Action == "ready" {
				w.resumeReminder()
				slog.Info("taskloom recovering skipped reminder", "task", id, "sequence", x.Sequence)
				break
			}
		}
		w.InterruptedAt = w.Sequence
		page.Tasks[id] = w
	}
	for id, w := range page.Tasks {
		st := p.state(id)

		st.waiting = ready[id]
		switch w.Status {
		case "running", "stopping":
			w.interrupt(p.now())
		case "queued":
			if ready[id] {
				// The journal has no message body. Rebuild an undelivered first wake.
				if !w.FirstWakeSent {
					w.LastCommit = 0
				}
				ev := p.event(id, fmt.Sprintf("[Taskloom] 任务 %s 尚未派发。先 read_task 核对已有操作，避免重复。", id))
				p.queue = append(p.queue, queued{task: id, ev: ev, delta: !w.FirstWakeSent})
			} else {
				w.Status = "checking"
				w.Due = p.now()
			}
		}
		st.work = w
	}
	p.journal = path
	p.cursor = page.Cursor
	return true, p.persist()
}

// Reuse the recovery namespace for sessions. Credential rotation for the same
// subject preserves history, reassigning the installation to another does not.
func (p *Platform) accountScope(v viewer) string {
	scope := sha256.Sum256([]byte(p.api.base + "\x00" + p.PlatformInstance() + "\x00" + v.Tenant + "\x00" + v.Subject))
	return fmt.Sprintf("%x", scope[:16])
}
