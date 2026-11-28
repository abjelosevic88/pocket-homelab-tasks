package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-tasks/internal/store"
)

// Cross-app links (Core docs/refs.md): every task is pocket://tasks/task/{id}.
// After any write (web, API, CalDAV, Nextcloud sync, capture, import, link
// tokens from Pocket AI and other apps) the store tells refsQueue, and a
// background worker hands Core what the task points to now: the pocket://
// items attached to it and the addresses in its title, notes and URL. A task
// in the trash points nowhere; one deleted for good is forgotten.

// entities are the kinds of item Tasks holds and where one opens.
var entities = []core.Entity{
	{Kind: "task", Name: "Task", Path: "/task/{id}", Also: []string{"/list/{_}?task={id}"}},
	{Kind: "list", Name: "List", Path: "/list/{id}"},
}

func taskURI(id int64) string { return core.URI("tasks", "task", strconv.FormatInt(id, 10)) }

// taskLinks is what a task points to: its attached Pocket items first, then
// the addresses in its title, notes, URL and attachment links.
func taskLinks(t *store.Task) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(u string) {
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	var text strings.Builder
	text.WriteString(t.Title + "\n" + t.Notes + "\n" + t.URL)
	for _, a := range t.Attachments {
		if a.URI != "" {
			add(a.URI)
			text.WriteString("\n" + a.Link)
		}
	}
	for _, l := range core.FindLinks(text.String()) {
		add(l)
	}
	return out
}

type refKey struct{ uid, id int64 }

// refsQueue holds the tasks whose links Core should hear about again.
type refsQueue struct {
	mu   sync.Mutex
	set  map[refKey]bool
	kick chan struct{}
}

// queueRefs is the store's TaskChanged: remember, the worker sends.
func (s *Server) queueRefs(uid int64, ids ...int64) {
	if !s.core.Configured() || uid == 0 {
		return
	}
	s.refs.mu.Lock()
	for _, id := range ids {
		s.refs.set[refKey{uid, id}] = true
	}
	s.refs.mu.Unlock()
	select {
	case s.refs.kick <- struct{}{}:
	default:
	}
}

// refsLoop sends queued tasks to Core one at a time, a moment after the last
// change (so a burst of edits is one call).
func (s *Server) refsLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.refs.kick:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
		s.refs.mu.Lock()
		batch := make([]refKey, 0, len(s.refs.set))
		for k := range s.refs.set {
			batch = append(batch, k)
		}
		s.refs.set = map[refKey]bool{}
		s.refs.mu.Unlock()
		for i, k := range batch {
			if i > 0 && len(batch) > 20 { // a big sync or import: go easy on Core
				select {
				case <-ctx.Done():
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
			s.sendRefs(ctx, k.uid, k.id)
		}
	}
}

// sendRefs tells Core what one task points to now (best effort).
func (s *Server) sendRefs(ctx context.Context, uid, id int64) {
	email := s.userEmail(ctx, uid)
	if email == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	uri := taskURI(id)
	t, err := s.store.GetTask(ctx, uid, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		err = s.core.DropRefs(ctx, email, uri)
	case err != nil:
		return
	default:
		to := []string{}
		if t.DeletedAt == "" {
			to = taskLinks(t)
		}
		_, err = s.core.SetRefs(ctx, email, core.RefFrom{URI: uri, Title: t.Title}, to)
	}
	if err != nil {
		s.log.Debug("pocket core: links not sent", "task", id, "err", err)
	}
}

// dropListRefs forgets a deleted list in Core (what pointed to it).
func (s *Server) dropListRefs(uid, id int64) {
	if !s.core.Configured() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if email := s.userEmail(ctx, uid); email != "" {
			_ = s.core.DropRefs(ctx, email, core.URI("tasks", "list", strconv.FormatInt(id, 10)))
		}
	}()
}

const refsBackfillKey = "refs.backfilled"

// backfillRefs walks each person's tasks once, the first time Tasks talks to
// a Core that keeps links, so tasks written before show up too. Slow on
// purpose; a person is marked done only when every call went through.
func (s *Server) backfillRefs(ctx context.Context) {
	for _, uid := range s.store.UserIDs(ctx) {
		if s.store.UserSetting(ctx, uid, refsBackfillKey) == "1" {
			continue
		}
		email := s.userEmail(ctx, uid)
		if email == "" {
			continue
		}
		tasks, err := s.store.LiveTasks(ctx, uid)
		if err != nil {
			continue
		}
		ok, sent := true, 0
		for _, t := range tasks {
			to := taskLinks(t)
			if len(to) == 0 {
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_, err := s.core.SetRefs(cctx, email, core.RefFrom{URI: taskURI(t.ID), Title: t.Title}, to)
			cancel()
			if err != nil {
				s.log.Info("pocket core: link backfill stopped, next start tries again", "user", uid, "err", err)
				ok = false
				break
			}
			sent++
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
		if ok {
			_ = s.store.SetUserSetting(ctx, uid, refsBackfillKey, "1")
			if sent > 0 {
				s.log.Info("pocket core: links of earlier tasks sent", "user", uid, "tasks", sent)
			}
		}
	}
}

// backlinksEmail names the signed-in person for the "Linked from" list.
func backlinksEmail(r *http.Request) string {
	if u := userFrom(r.Context()); u != nil {
		return u.Email
	}
	return ""
}

// ---- attachments from Pocket (Core docs/attach.md) ----

// pocketPick is one item picked in Core's "Attach from Pocket".
type pocketPick struct {
	URI     string `json:"uri"`
	AppName string `json:"app_name"`
	Title   string `json:"title"`
	Mime    string `json:"mime"`
	Size    int64  `json:"size"`
	URL     string `json:"url"`
}

func cut(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "")
	}
	return s
}

// handleAttachFromPocket adds files kept in other Pocket apps to a task, by
// reference: POST /tasks/{id}/attachments/pocket {"items": [picks]}. Items
// already on the task are skipped. Nothing goes into the task's iCalendar.
func (s *Server) handleAttachFromPocket(w http.ResponseWriter, r *http.Request) {
	ctx, uid := r.Context(), me(r)
	t, err := s.store.GetTask(ctx, uid, idParam(r, "id"))
	if err != nil || t.DeletedAt != "" {
		s.fail(w, store.ErrNotFound, "get task")
		return
	}
	var in struct {
		Items []pocketPick `json:"items"`
	}
	if err := decode(r, &in); err != nil || len(in.Items) == 0 {
		writeErr(w, http.StatusBadRequest, "nothing picked")
		return
	}
	if len(in.Items) > 50 {
		writeErr(w, http.StatusBadRequest, "at most 50 at a time")
		return
	}
	added := 0
	for _, p := range in.Items {
		ref, ok := core.ParseURI(p.URI)
		if !ok {
			writeErr(w, http.StatusBadRequest, "not a Pocket item: "+cut(p.URI, 80))
			return
		}
		uri := ref.String()
		if s.store.HasAttachmentURI(ctx, uid, t.ID, uri) {
			continue
		}
		link := strings.TrimSpace(p.URL)
		if len(link) > 1000 || !(strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://")) {
			link = ""
		}
		name := cut(p.Title, 300)
		if name == "" {
			name = ref.ID
		}
		size := p.Size
		if size < 0 {
			size = 0
		}
		a := &store.Attachment{UserID: uid, TaskID: t.ID, Name: name, Size: size, Type: cut(p.Mime, 120), URI: uri, Link: link, App: cut(p.AppName, 80)}
		if err := s.store.AddAttachment(ctx, a); err != nil {
			s.fail(w, err, "store attachment")
			return
		}
		added++
	}
	if added > 0 {
		s.store.AddActivity(ctx, uid, t.ID, "updated", "attachment")
		s.touch()
	}
	t, _ = s.store.GetTask(ctx, uid, t.ID)
	writeJSON(w, http.StatusCreated, t)
}
