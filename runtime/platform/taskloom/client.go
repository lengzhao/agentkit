package taskloom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// client calls the shared Taskloom business API with the Agent's own
// credential. The wake loop only reads: the Agent writes through its tools,
// so the adapter never acts on a task by itself. The one write here is
// comment, used only by the operator's /task post command.
type client struct {
	base          string
	authorization string
	currentAuth   func() (string, error)
	http          *http.Client
}

func (c *client) authHeader() (string, error) {
	if c.currentAuth != nil {
		return c.currentAuth()
	}
	return c.authorization, nil
}

// errGone is a task the Agent may no longer read (404/403): removed from the
// task, or the task is outside its tenant now.
var errGone = errors.New("task not readable")

// errAuth means the credential itself is rejected; retrying cannot help until
// an operator issues a new one.
var errAuth = errors.New("taskloom credential rejected")

// errBadCursor means the change feed rejected the cursor: malformed (400), or
// older than the retained events (409 resync_required). Either way the adapter
// resynchronizes from the task list.
var errBadCursor = errors.New("taskloom change cursor rejected")

type viewer struct {
	Tenant, Subject, Kind, Prompt string
	PromptVersion                 int64
}

type change struct {
	TaskID, Kind, Action, Reason string
	Sequence                     int64
}

type changePage struct {
	Changes []change
	Cursor  string
}

// pending is one row of the Agent's own task list. ForMe is set when the
// task's next step waits on the Agent; other rows (e.g. a task blocked on its
// required subtasks) have nothing for it to do yet.
type pending struct {
	TaskID, Title string
	NextActor     string
	ForMe         bool
}

// listRow is the part of a GET /tasks row the adapter reads.
type listRow struct {
	Task      struct{ ID, Title string }
	NextActor string
	ForMe     bool
}

type commitView struct {
	ID, Author, Kind, Body string
	Files                  []string
	Links                  []struct{ URL string }
	Sequence               int64
}

// taskDetail is one GET /tasks/{id} view: the task and one timeline page in
// ascending order; Earlier tells that older commits precede the page.
type taskDetail struct {
	Task    struct{ ID, Title string }
	Commits []commitView
	Earlier bool
}

func (c *client) me(ctx context.Context) (viewer, error) {
	var v viewer
	return v, c.get(ctx, "/me", &v)
}

func (c *client) changes(ctx context.Context, cursor string) (changePage, error) {
	var p changePage
	path := "/changes"
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	err := c.get(ctx, path, &p)
	if cursor != "" && (errors.Is(err, errBadRequest) || errors.Is(err, errConflict)) {
		err = fmt.Errorf("%w: %v", errBadCursor, err)
	}
	return p, err
}

// errBadRequest is any 400; only the caller knows which input was rejected.
var errBadRequest = errors.New("bad request")

// errConflict is any 409; only the caller knows which state conflicted.
var errConflict = errors.New("conflict")

// inbox reads the Agent's own tasks (GET /tasks?mine=true, the whole list).
func (c *client) inbox(ctx context.Context) ([]pending, error) {
	var rows []listRow
	if err := c.get(ctx, "/tasks?mine=true", &rows); err != nil {
		return nil, err
	}
	out := make([]pending, 0, len(rows))
	for _, r := range rows {
		out = append(out, pending{TaskID: r.Task.ID, Title: r.Task.Title, NextActor: r.NextActor, ForMe: r.ForMe})
	}
	return out, nil
}

// commitsAfter returns the task title and its commits after a sequence, in
// ascending order. The view carries the newest page; older pages are read
// with ?before= until the page reaches the given sequence. With latestOnly
// only the newest page is read: enough to learn the current sequence when
// the history itself is not reported.
func (c *client) commitsAfter(ctx context.Context, taskID string, after int64, latestOnly bool) (string, []commitView, error) {
	var (
		title  string
		out    []commitView
		before int64
	)
	for {
		path := "/tasks/" + url.PathEscape(taskID)
		if before > 0 {
			path += "?before=" + strconv.FormatInt(before, 10)
		}
		var d taskDetail
		if err := c.get(ctx, path, &d); err != nil {
			return "", nil, err
		}
		if title == "" {
			title = d.Task.Title
		}
		var page []commitView
		for _, cv := range d.Commits {
			if cv.Sequence > after {
				page = append(page, cv)
			}
		}
		out = append(page, out...)
		if latestOnly || !d.Earlier || len(d.Commits) == 0 || len(page) < len(d.Commits) {
			return title, out, nil
		}
		before = d.Commits[0].Sequence
	}
}

func (c *client) get(ctx context.Context, path string, into any) error {
	return c.do(ctx, http.MethodGet, path, nil, "", into)
}

// do sends one request. A write carries a JSON body and its Idempotency-Key;
// a nil into discards the response body.
func (c *client) do(ctx context.Context, method, path string, payload any, idempotencyKey string, into any) error {
	var reqBody io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reqBody)
	if err != nil {
		return err
	}
	auth, err := c.authHeader()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return errAuth
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w: %s %s: %d", errGone, method, path, resp.StatusCode)
	case resp.StatusCode == http.StatusBadRequest:
		return fmt.Errorf("%w: %s %s: %s", errBadRequest, method, path, strings.TrimSpace(string(body)))
	case resp.StatusCode == http.StatusConflict:
		return fmt.Errorf("%w: %s %s: %s", errConflict, method, path, strings.TrimSpace(string(body)))
	case resp.StatusCode/100 != 2:
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(body, into)
}

func newClient(base, authorization string, timeout time.Duration) *client {
	return &client{
		base:          strings.TrimRight(base, "/"),
		authorization: authorization,
		http:          &http.Client{Timeout: timeout},
	}
}

// taskRow is one GET /tasks row as the /task command shows it.
type taskRow struct {
	Task      struct{ ID, Title string }
	Position  struct{ Status, State, Waiting string }
	Assignee  string
	NextActor string
	ForMe     bool
	UpdatedAt time.Time
}

// listTasks reads one page of the tasks the Agent may read: its own work when
// mine is set, otherwise every readable task; query keeps tasks whose title or
// goal holds every word.
func (c *client) listTasks(ctx context.Context, mine bool, query string, limit int) ([]taskRow, error) {
	q := url.Values{}
	if mine {
		q.Set("mine", "true")
	}
	if query = strings.TrimSpace(query); query != "" {
		q.Set("q", query)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/tasks"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var rows []taskRow
	return rows, c.get(ctx, path, &rows)
}

// taskPage is the part of GET /tasks/{id} the /task show command prints.
type taskPage struct {
	Wait *struct{}
	Task struct {
		ID, Title, Goal, Criteria, Owner string
	}
	Position  struct{ Status, State, Waiting string }
	Assignee  string
	NextActor string
	Questions []struct {
		Asker, Body string
	}
	Children []struct {
		TaskID, Title, Status string
		Required              bool
	}
	Commits []struct {
		Author, Kind, Body string
		Sequence           int64
		CreatedAt          time.Time
	}
	Earlier    bool
	CanComment bool
}

func (c *client) task(ctx context.Context, taskID string) (taskPage, error) {
	var v taskPage
	return v, c.get(ctx, "/tasks/"+url.PathEscape(taskID), &v)
}

// comment appends a message commit to the task's timeline as the Agent.
func (c *client) comment(ctx context.Context, taskID, body, idempotencyKey string) error {
	return c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(taskID)+"/commits",
		map[string]string{"Body": body}, idempotencyKey, nil)
}
