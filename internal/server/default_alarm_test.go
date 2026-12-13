package server

import (
	"strings"
	"testing"
	"time"
)

// A timed task that comes over CalDAV without an alarm gets the person's default alarm, once.
func TestCalDAVDefaultAlarm(t *testing.T) {
	s, h := testServer(t)
	me := newPerson(t, s, h, "alice@example.com")
	day := time.Now().AddDate(0, 0, 7).Format("20060102")
	todo := func(uid, due, extra string) string {
		return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VTODO\r\nUID:" + uid + "\r\nSUMMARY:" + uid + "\r\n" + due + "\r\nSTATUS:NEEDS-ACTION\r\n" + extra + "END:VTODO\r\nEND:VCALENDAR\r\n"
	}
	timedDue, dayDue := "DUE:"+day+"T101500", "DUE;VALUE=DATE:"+day
	path := func(uid string) string { return "/dav/calendars/alice/inbox/" + uid + ".ics" }
	stored := func(uid string) (string, string) {
		w, _ := me.do("GET", path(uid), nil)
		if w.Code != 200 {
			t.Fatalf("get %s: %d", uid, w.Code)
		}
		return w.Body.String(), w.Header().Get("ETag")
	}

	// no default alarm: stored as sent
	w, _ := me.do("PUT", path("none"), todo("none", timedDue, ""), "Content-Type", "text/calendar", "If-None-Match", "*")
	if w.Code != 201 || w.Header().Get("ETag") == "" {
		t.Fatalf("put without a default: %d etag %q", w.Code, w.Header().Get("ETag"))
	}
	if ics, _ := stored("none"); strings.Contains(ics, "VALARM") {
		t.Errorf("an alarm without a default alarm: %s", ics)
	}

	if w, _ := me.do("PUT", "/api/v1/settings", map[string]any{"default_alarm": "PT0S"}); w.Code != 200 {
		t.Fatalf("settings: %d %s", w.Code, w.Body.String())
	}

	// new and timed: the alarm is added, and no ETag says the client must read it again
	w, _ = me.do("PUT", path("timed"), todo("timed", timedDue, ""), "Content-Type", "text/calendar", "If-None-Match", "*")
	if w.Code != 201 || w.Header().Get("ETag") != "" {
		t.Fatalf("put timed: %d etag %q", w.Code, w.Header().Get("ETag"))
	}
	ics, etag := stored("timed")
	if !strings.Contains(ics, "BEGIN:VALARM") || !strings.Contains(ics, "TRIGGER:PT0S") || etag == "" {
		t.Fatalf("no default alarm on a timed task: %q %s", etag, ics)
	}
	var fireAt string
	if err := s.store.DB.QueryRow(`SELECT a.fire_at FROM alarms a JOIN tasks t ON t.id = a.task_id WHERE t.uid = 'timed'`).Scan(&fireAt); err != nil || fireAt == "" {
		t.Errorf("the alarm has no time to fire at: %q %v", fireAt, err)
	}

	// the client that read it sends it back with the alarm: nothing changes
	w, _ = me.do("PUT", path("timed"), strings.Replace(ics, "SUMMARY:timed", "SUMMARY:timed 2", 1), "Content-Type", "text/calendar", "If-Match", etag)
	if w.Code != 204 || w.Header().Get("ETag") == "" {
		t.Fatalf("put back: %d etag %q", w.Code, w.Header().Get("ETag"))
	}
	if kept, _ := stored("timed"); strings.Count(kept, "BEGIN:VALARM") != 1 {
		t.Errorf("alarms after an edit: %s", kept)
	}
	// taken off on purpose: it stays off
	w, _ = me.do("PUT", path("timed"), todo("timed", timedDue, ""), "Content-Type", "text/calendar", "If-Match", w.Header().Get("ETag"))
	if w.Code != 204 || w.Header().Get("ETag") == "" {
		t.Fatalf("put without the alarm: %d etag %q", w.Code, w.Header().Get("ETag"))
	}
	if off, _ := stored("timed"); strings.Contains(off, "VALARM") {
		t.Errorf("a removed alarm came back: %s", off)
	}

	// a day without a time: none; once it gets a time: the default
	w, _ = me.do("PUT", path("day"), todo("day", dayDue, ""), "Content-Type", "text/calendar", "If-None-Match", "*")
	if w.Code != 201 || w.Header().Get("ETag") == "" {
		t.Fatalf("put day: %d etag %q", w.Code, w.Header().Get("ETag"))
	}
	if ics, _ := stored("day"); strings.Contains(ics, "VALARM") {
		t.Errorf("an alarm on a task without a time: %s", ics)
	}
	w, _ = me.do("PUT", path("day"), todo("day", timedDue, ""), "Content-Type", "text/calendar", "If-Match", w.Header().Get("ETag"))
	if w.Code != 204 || w.Header().Get("ETag") != "" {
		t.Fatalf("day gets a time: %d etag %q", w.Code, w.Header().Get("ETag"))
	}
	if ics, _ := stored("day"); !strings.Contains(ics, "TRIGGER:PT0S") {
		t.Errorf("no default alarm once the task got a time: %s", ics)
	}

	// its own alarm: kept as it is
	own := "BEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:own\r\nTRIGGER:-PT15M\r\nEND:VALARM\r\n"
	w, _ = me.do("PUT", path("own"), todo("own", timedDue, own), "Content-Type", "text/calendar", "If-None-Match", "*")
	if w.Code != 201 || w.Header().Get("ETag") == "" {
		t.Fatalf("put with an alarm: %d etag %q", w.Code, w.Header().Get("ETag"))
	}
	if ics, _ := stored("own"); strings.Count(ics, "BEGIN:VALARM") != 1 || !strings.Contains(ics, "TRIGGER:-PT15M") {
		t.Errorf("a task's own alarm was changed: %s", ics)
	}
}
