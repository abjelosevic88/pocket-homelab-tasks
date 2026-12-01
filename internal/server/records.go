package server

import (
	"net/http"
	"strconv"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// Listed fields only (pocket:records, docs/records.md in pocket-homelab-core):
// what a reader that only analyses (Pocket Insights) may read of a person's
// tasks. The SDK sends every task cut down to taskRecordFields: titles,
// lists, status, priority, dates, estimates and counts. A task's notes, its
// location and web link, its alarms' texts and its attachments' names and
// contents never leave the app.

// taskRecordFields is the allowlist for a task.
var taskRecordFields = []string{
	"id", "title", "list_id", "list", "area", "parent_id", "status", "priority",
	"created_at", "updated_at", "completed_at", "start", "due", "estimate_min",
	"someday", "repeating", "tags[]", "subtask_count", "subtask_done", "attachments[].type",
}

// records is the route's declaration; its Kinds are filled per server
// (s.recordsRoute), the package value serves linkAllows and the manifest.
var records = &core.Records{
	Schema: "1",
	Meta: func(*http.Request) (map[string]any, error) {
		return map[string]any{"app": "pocket-tasks", "version": Version}, nil
	},
	Kinds: []core.RecordKind{{Kind: "task", Fields: taskRecordFields}},
}

// taskRecord is one task as the records route lists it (before the SDK cuts
// it down to the allowlist).
type taskRecord struct {
	ID           int64          `json:"id"`
	Title        string         `json:"title"`
	ListID       int64          `json:"list_id"`
	List         string         `json:"list"`
	Area         string         `json:"area"`
	ParentID     *int64         `json:"parent_id"`
	Status       string         `json:"status"`
	Priority     int            `json:"priority"` // iCalendar: 0 none, 1 highest … 9 lowest
	CreatedAt    string         `json:"created_at"`
	UpdatedAt    string         `json:"updated_at"`
	CompletedAt  *string        `json:"completed_at"`
	Start        *string        `json:"start"`
	Due          *string        `json:"due"`
	EstimateMin  *int           `json:"estimate_min"`
	Someday      bool           `json:"someday"`
	Repeating    bool           `json:"repeating"`
	Tags         []string       `json:"tags"`
	SubtaskCount int            `json:"subtask_count"`
	SubtaskDone  int            `json:"subtask_done"`
	Attachments  []recordAttach `json:"attachments"`
}

// recordAttach is one file kept on a task: only its type is listed.
type recordAttach struct {
	Type string `json:"type"`
}

// recordsRoute is records with this server's listing.
func (s *Server) recordsRoute() *core.Records {
	rs := *records
	rs.Kinds = []core.RecordKind{{Kind: "task", Fields: taskRecordFields, List: s.listTaskRecords}}
	return &rs
}

// listTaskRecords lists the person's tasks that are not in the trash (the
// same ones the export holds).
func (s *Server) listTaskRecords(r *http.Request) (map[string]any, error) {
	ctx, uid := r.Context(), me(r)
	tasks, err := s.store.LiveTasks(ctx, uid)
	if err != nil {
		return nil, err
	}
	lists, err := s.store.ListLists(ctx, uid)
	if err != nil {
		return nil, err
	}
	areas, err := s.store.ListAreas(ctx, uid)
	if err != nil {
		return nil, err
	}
	areaName := map[int64]string{}
	for _, a := range areas {
		areaName[a.ID] = a.Name
	}
	listName, listArea := map[int64]string{}, map[int64]string{}
	for _, l := range lists {
		listName[l.ID] = l.Name
		if l.AreaID != nil {
			listArea[l.ID] = areaName[*l.AreaID]
		}
	}
	subs, subsDone := map[int64]int{}, map[int64]int{}
	for _, t := range tasks {
		if t.ParentID != nil {
			subs[*t.ParentID]++
			if t.Status == "done" {
				subsDone[*t.ParentID]++
			}
		}
	}
	out := make(map[string]any, len(tasks))
	for _, t := range tasks {
		tags := t.Tags
		if tags == nil {
			tags = []string{}
		}
		atts := make([]recordAttach, 0, len(t.Attachments))
		for _, a := range t.Attachments {
			atts = append(atts, recordAttach{Type: a.Type})
		}
		out[strconv.FormatInt(t.ID, 10)] = taskRecord{ID: t.ID, Title: t.Title, ListID: t.ListID, List: listName[t.ListID], Area: listArea[t.ListID],
			ParentID: t.ParentID, Status: t.Status, Priority: t.Priority, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
			CompletedAt: t.CompletedAt, Start: t.Start, Due: t.Due, EstimateMin: t.EstimateMin, Someday: t.Someday, Repeating: t.Repeat != nil,
			Tags: tags, SubtaskCount: subs[t.ID], SubtaskDone: subsDone[t.ID], Attachments: atts}
	}
	return out, nil
}
