package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-tasks/internal/store"
)

// recordsCore answers introspection for link tokens acting for alice:
// pcx_records (pocket:records, Pocket Insights) and pcx_export (move:export).
func recordsCore(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/auth/introspect" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var in struct{ Token string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		scope := map[string]string{"pcx_records": core.ScopeRecords, "pcx_export": core.ScopeMoveExport}[in.Token]
		if scope == "" {
			_, _ = w.Write([]byte(`{"active":false}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"active": true, "kind": "delegated", "iss": "http://core.test", "scope": scope,
			"audience": "tasks", "app": map[string]any{"id": 12, "slug": "insights", "name": "Pocket Insights"},
			"user": map[string]any{"id": 1, "sub": "alice-sub", "email": "alice@example.com", "name": "Alice"}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestRecordsContract: the pocket:records route lists the person's tasks cut
// down to the allowlist, nobody else's, never a task's notes, location, link
// or attachment names, and the scope reaches that route only. With
// RECORDS_FIXTURE set it writes the answer there (Pocket Insights' fixture;
// invented data only).
func TestRecordsContract(t *testing.T) {
	fakeCoreURL = recordsCore(t).URL
	t.Cleanup(func() { fakeCoreURL = "" })
	s, h := testServer(t)
	alice := newPerson(t, s, h, "alice@example.com")
	bob := newPerson(t, s, h, "bob@example.com")
	ctx := context.Background()

	_, area := alice.do("POST", "/api/v1/areas", map[string]any{"name": "Home"})
	w, list := alice.do("POST", "/api/v1/lists", map[string]any{"name": "Garden", "area_id": area["id"]})
	if w.Code != 201 {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	w, parent := alice.do("POST", "/api/v1/tasks", map[string]any{"title": "Plant the hedge", "list_id": list["id"],
		"notes": "SECRET-NOTES buy from the nursery on Elm street", "location": "SECRET-PLACE 12 Elm Street", "url": "https://example.com/SECRET-LINK?token=abc",
		"priority": 1, "start": "2026-11-20", "due": "2026-11-28", "estimate_min": 90, "tags": []string{"garden", "weekend"},
		"repeat": map[string]any{"rrule": "FREQ=YEARLY", "from": "due"}, "alarms": []map[string]any{{"trigger": "-PT1H", "description": "SECRET-ALARM"}}})
	if w.Code != 201 {
		t.Fatalf("task: %d %s", w.Code, w.Body.String())
	}
	if w, _ := alice.do("POST", "/api/v1/tasks", map[string]any{"title": "Dig the holes", "list_id": list["id"], "parent_id": parent["id"], "status": "done", "completed_at": "2026-11-21T09:30:00Z"}); w.Code != 201 {
		t.Fatalf("subtask: %d %s", w.Code, w.Body.String())
	}
	if w, _ := alice.do("POST", "/api/v1/tasks", map[string]any{"title": "Read the hedge guide", "someday": true, "priority": 5}); w.Code != 201 {
		t.Fatalf("someday: %d", w.Code)
	}
	if w, _ := bob.do("POST", "/api/v1/tasks", map[string]any{"title": "Bob's private task"}); w.Code != 201 {
		t.Fatalf("bob: %d", w.Code)
	}
	u, _ := s.store.GetUserByEmail(ctx, "alice@example.com")
	if err := s.store.AddAttachment(ctx, &store.Attachment{UserID: u.ID, TaskID: int64(parent["id"].(float64)), Name: "SECRET-FILE-hedge-plan.pdf", Size: 12, Type: "application/pdf", Path: "/data/files/SECRET-PATH"}); err != nil {
		t.Fatal(err)
	}

	ins := &client{t: t, h: h, token: "pcx_records"}
	w, _ = ins.do("GET", core.RecordsPath, nil)
	if w.Code != 200 {
		t.Fatalf("records: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	var ans core.RecordList
	if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil {
		t.Fatal(err)
	}
	if ans.Format != "pocket-records/1" || !ans.Filtered || !ans.Full || ans.Meta["schema_version"] != "1" || ans.Meta["app"] != "pocket-tasks" {
		t.Fatalf("header: %s", body)
	}
	titles := []string{}
	seen := map[string]bool{}
	for _, c := range ans.Changes {
		if c.Kind != "task" {
			t.Fatalf("kind %q", c.Kind)
		}
		titles = append(titles, c.Record.(map[string]any)["title"].(string))
		for _, p := range core.RecordPaths(c.Record) {
			seen[p] = true
		}
	}
	sort.Strings(titles)
	if strings.Join(titles, "|") != "Dig the holes|Plant the hedge|Read the hedge guide" {
		t.Fatalf("titles %v", titles)
	}
	for _, f := range records.Contract()["task"] {
		if !seen[f] {
			t.Errorf("listed field %s is in no record", f)
		}
	}
	for _, bad := range []string{"Bob's private task", "SECRET", "Elm", "token=abc", "hedge-plan", "/data/files", `"notes"`, `"location"`, `"url"`, `"alarms"`, `"name"`} {
		if strings.Contains(body, bad) {
			t.Errorf("%q crossed: %s", bad, body)
		}
	}
	for _, c := range ans.Changes {
		rec := c.Record.(map[string]any)
		if rec["title"] == "Plant the hedge" && (rec["list"] != "Garden" || rec["area"] != "Home" || rec["subtask_count"] != float64(1) || rec["subtask_done"] != float64(1) || rec["repeating"] != true) {
			t.Errorf("parent %v", rec)
		}
	}

	// pocket:records reaches the records route and nothing else
	for _, p := range []string{"/api/v1/export.json", "/api/v1/export.ics", core.PortablePath, "/api/v1/tasks", "/api/v1/lists"} {
		if w, _ := ins.do("GET", p, nil); w.Code != 403 {
			t.Errorf("pocket:records GET %s: %d", p, w.Code)
		}
	}
	if w, _ := ins.do("POST", "/api/v1/tasks", map[string]any{"title": "x"}); w.Code != 403 {
		t.Errorf("pocket:records POST: %d", w.Code)
	}
	// move:export does not reach the records route (but still the export)
	exp := &client{t: t, h: h, token: "pcx_export"}
	if w, _ := exp.do("GET", core.RecordsPath, nil); w.Code != 403 {
		t.Errorf("move:export reached records: %d", w.Code)
	}
	if w, _ := exp.do("GET", "/api/v1/export.json", nil); w.Code != 200 {
		t.Errorf("move:export export: %d", w.Code)
	}

	if p := os.Getenv("RECORDS_FIXTURE"); p != "" {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
