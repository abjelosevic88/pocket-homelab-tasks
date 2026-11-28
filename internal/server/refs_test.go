package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// refsCore is a Core that keeps what Tasks says about links.
type refsCore struct {
	mu      sync.Mutex
	set     map[string][]string // uri → last "to"
	titles  map[string]string
	users   map[string]string // uri → user
	dropped []string
}

func newRefsCore(t *testing.T) (*refsCore, *httptest.Server) {
	t.Helper()
	c := &refsCore{set: map[string][]string{}, titles: map[string]string{}, users: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/refs" && r.Method == http.MethodPut:
			var in struct {
				User string `json:"user"`
				From struct{ URI, Title string }
				To   []string `json:"to"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			c.mu.Lock()
			c.set[in.From.URI], c.titles[in.From.URI], c.users[in.From.URI] = in.To, in.From.Title, in.User
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"to": in.To})
		case r.URL.Path == "/api/v1/refs" && r.Method == http.MethodDelete:
			c.mu.Lock()
			c.dropped = append(c.dropped, r.URL.Query().Get("uri"))
			c.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/refs/backlinks":
			_, _ = w.Write([]byte(`[{"uri":"pocket://notes/note/5","app":"notes","app_name":"Pocket Notes","kind":"note","title":"Plan","url":"https://notes.example/note/5","updated_at":"2026-11-28T10:00:00Z"}]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return c, srv
}

// wait until the last links Core heard for uri satisfy ok.
func (c *refsCore) wait(t *testing.T, uri string, ok func(to []string, seen bool) bool) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		to, seen := c.set[uri]
		c.mu.Unlock()
		if ok(to, seen) {
			return to
		}
		if time.Now().After(deadline) {
			t.Fatalf("links for %s never matched; last: %v (seen %v)", uri, to, seen)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func pick(uri, title, url string) map[string]any {
	return map[string]any{"uri": uri, "app": "files", "app_name": "Pocket Files", "kind": "file", "id": "12", "title": title, "mime": "application/pdf", "size": 2048, "url": url}
}

func attachmentsOf(task map[string]any) []map[string]any {
	out := []map[string]any{}
	list, _ := task["attachments"].([]any)
	for _, a := range list {
		out = append(out, a.(map[string]any))
	}
	return out
}

// Files attached from other Pocket apps are the person's own: nobody else
// can add to, see or remove them.
func TestAttachFromPocketPerPerson(t *testing.T) {
	s, h := testServer(t)
	alice := newPerson(t, s, h, "alice@example.com")
	bob := newPerson(t, s, h, "bob@example.com")
	_, task := alice.do("POST", "/api/v1/tasks", map[string]any{"title": "Sign the lease"})
	id := itoa(int(task["id"].(float64)))
	file := pick("pocket://files/file/12", "Lease.pdf", "https://files.example/file/12")

	w, got := alice.do("POST", "/api/v1/tasks/"+id+"/attachments/pocket", map[string]any{"items": []any{file}})
	if w.Code != 201 {
		t.Fatalf("attach: %d %s", w.Code, w.Body.String())
	}
	as := attachmentsOf(got)
	if len(as) != 1 || as[0]["uri"] != "pocket://files/file/12" || as[0]["name"] != "Lease.pdf" || as[0]["url"] != "https://files.example/file/12" || as[0]["app"] != "Pocket Files" || as[0]["type"] != "application/pdf" || as[0]["size"] != float64(2048) {
		t.Fatalf("attachment: %v", as)
	}
	aid := itoa(int(as[0]["id"].(float64)))
	// the same file twice stays one
	if _, again := alice.do("POST", "/api/v1/tasks/"+id+"/attachments/pocket", map[string]any{"items": []any{file}}); len(attachmentsOf(again)) != 1 {
		t.Errorf("attached twice: %v", attachmentsOf(again))
	}
	// not a Pocket item
	if w, _ := alice.do("POST", "/api/v1/tasks/"+id+"/attachments/pocket", map[string]any{"items": []any{pick("https://evil.example/x", "x", "")}}); w.Code != 400 {
		t.Errorf("web address accepted as a Pocket item: %d", w.Code)
	}
	// opening it goes to the app that keeps it
	if w, _ := alice.do("GET", "/api/v1/tasks/"+id+"/attachments/"+aid, nil); w.Code != 302 || w.Header().Get("Location") != "https://files.example/file/12" {
		t.Errorf("open: %d %q", w.Code, w.Header().Get("Location"))
	}

	// bob: not his task
	if w, _ := bob.do("POST", "/api/v1/tasks/"+id+"/attachments/pocket", map[string]any{"items": []any{file}}); w.Code != 404 {
		t.Errorf("bob attaches to alice's task: %d", w.Code)
	}
	if w, _ := bob.do("GET", "/api/v1/tasks/"+id+"/attachments/"+aid, nil); w.Code != 404 {
		t.Errorf("bob opens alice's attachment: %d", w.Code)
	}
	if w, _ := bob.do("DELETE", "/api/v1/tasks/"+id+"/attachments/"+aid, nil); w.Code != 404 {
		t.Errorf("bob removes alice's attachment: %d", w.Code)
	}
	if _, still := alice.do("GET", "/api/v1/tasks/"+id, nil); len(attachmentsOf(still)) != 1 {
		t.Errorf("alice's attachment gone after bob's tries: %v", attachmentsOf(still))
	}
	// alice removes it
	if w, _ := alice.do("DELETE", "/api/v1/tasks/"+id+"/attachments/"+aid, nil); w.Code != 204 {
		t.Errorf("remove: %d", w.Code)
	}
	if _, after := alice.do("GET", "/api/v1/tasks/"+id, nil); len(attachmentsOf(after)) != 0 {
		t.Errorf("still attached: %v", attachmentsOf(after))
	}
	// nothing of it goes into the task's iCalendar
	if w, _ := alice.do("GET", "/api/v1/tasks/"+id+"/ics", nil); strings.Contains(w.Body.String(), "ATTACH") {
		t.Errorf("attachment in the iCalendar: %s", w.Body.String())
	}
}

// Core hears what a task points to: the Pocket items attached to it and the
// addresses in its notes; nothing once it is in the trash; it is forgotten
// when deleted for good. CalDAV writes count too.
func TestTaskRefs(t *testing.T) {
	c, srv := newRefsCore(t)
	fakeCoreURL = srv.URL
	t.Cleanup(func() { fakeCoreURL = "" })
	s, h := testServer(t)
	alice := newPerson(t, s, h, "alice@example.com")

	_, task := alice.do("POST", "/api/v1/tasks", map[string]any{"title": "Pay rent", "notes": "See pocket://notes/note/5 and https://money.example/tx/9."})
	id := itoa(int(task["id"].(float64)))
	uri := "pocket://tasks/task/" + id
	c.wait(t, uri, func(to []string, _ bool) bool {
		return slices.Contains(to, "pocket://notes/note/5") && slices.Contains(to, "https://money.example/tx/9")
	})

	if w, _ := alice.do("POST", "/api/v1/tasks/"+id+"/attachments/pocket", map[string]any{"items": []any{pick("pocket://files/file/12", "Lease.pdf", "https://files.example/file/12")}}); w.Code != 201 {
		t.Fatalf("attach: %d", w.Code)
	}
	to := c.wait(t, uri, func(to []string, _ bool) bool { return slices.Contains(to, "pocket://files/file/12") })
	if !slices.Contains(to, "pocket://notes/note/5") || to[0] != "pocket://files/file/12" {
		t.Errorf("links after attaching: %v", to)
	}
	c.mu.Lock()
	title, user := c.titles[uri], c.users[uri]
	c.mu.Unlock()
	if title != "Pay rent" || user != "alice@example.com" {
		t.Errorf("from: %q for %q", title, user)
	}

	// "Linked from" for the task page
	w, out := alice.do("GET", "/api/v1/pocket/backlinks?kind=task&id="+id, nil)
	if items, _ := out["items"].([]any); w.Code != 200 || len(items) != 1 {
		t.Errorf("backlinks: %d %s", w.Code, w.Body.String())
	}
	if w, _ := (&client{t: t, h: h}).do("GET", "/api/v1/pocket/backlinks?kind=task&id="+id, nil); w.Code != 401 {
		t.Errorf("backlinks without sign-in: %d", w.Code)
	}

	// trash: points nowhere; deleted for good: forgotten
	alice.do("DELETE", "/api/v1/tasks/"+id, nil)
	c.wait(t, uri, func(to []string, seen bool) bool { return seen && len(to) == 0 })
	if w, _ := alice.do("DELETE", "/api/v1/trash/"+id, nil); w.Code >= 300 {
		t.Fatalf("purge: %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		gone := slices.Contains(c.dropped, uri)
		c.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never dropped; dropped = %v", c.dropped)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// a phone writing over CalDAV
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VTODO\r\nUID:refs-1\r\nSUMMARY:From the phone\r\nDESCRIPTION:pocket://contacts/contact/3\r\nSTATUS:NEEDS-ACTION\r\nEND:VTODO\r\nEND:VCALENDAR\r\n"
	if w, _ := alice.do("PUT", "/dav/calendars/alice/inbox/refs-1.ics", ics, "Content-Type", "text/calendar", "If-None-Match", "*"); w.Code != 201 {
		t.Fatalf("caldav put: %d %s", w.Code, w.Body.String())
	}
	ok := false
	deadline = time.Now().Add(5 * time.Second)
	for !ok && time.Now().Before(deadline) {
		c.mu.Lock()
		for u, to := range c.set {
			if c.titles[u] == "From the phone" && slices.Contains(to, "pocket://contacts/contact/3") {
				ok = true
			}
		}
		c.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	if !ok {
		t.Errorf("CalDAV write never reached Core's links")
	}
}
