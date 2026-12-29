package server

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/jrobijn/instruction-session-scheduler/apps/scheduler/backend/internal/scheduling"
)

// TestLoadBuddies pins that buddies are listed in the order they were added to their buddy
// group (not by student id): the scheduler places a student near their first placed buddy.
func TestLoadBuddies(t *testing.T) {
	e := newTestEnv(t)
	g := e.group("G")
	a, b, c := e.student("A", g), e.student("B", g), e.student("C", g)
	d, f := e.student("D", g), e.student("F", g)
	e.student("Alone", g)
	e.buddies(c, a, b) // added out of id order
	e.buddies(f, d)

	got, err := loadBuddies(e.srv.db)
	if err != nil {
		t.Fatal(err)
	}

	want := scheduling.Buddies{
		a: {c, b},
		b: {c, a},
		c: {a, b},
		d: {f},
		f: {d},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("loadBuddies = %v, want %v (students without a buddy group absent)", got, want)
	}
}

// TestLoadBuddyGroups pins what pages build buddy groups from: members in the order they were
// added (their names make the buddy group's name), deleted students left out, and each
// member's group, if any.
func TestLoadBuddyGroups(t *testing.T) {
	e := newTestEnv(t)
	g := e.group("G")
	a, b, c := e.student("A", g), e.student("B", g), e.student("C", g)
	gone := e.student("Gone", g)
	loose := e.insert("INSERT INTO students (first_name, last_name, email) VALUES ('Loose', 'X', 'loose@example.com') RETURNING id")
	e.student("Alone", g)
	bg := e.buddies(c, gone, a, loose) // added out of id order
	other := e.buddies(b)
	e.exec("UPDATE students SET deleted_at = UTC_TIMESTAMP() WHERE id = ?", gone)

	got, err := loadBuddyGroups(e.srv.db)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 2 {
		t.Fatalf("loadBuddyGroups has %d buddy groups, want 2: %v", len(got), got)
	}

	var members []string
	for _, m := range got[bg] {
		group := "none"
		if m.GroupName != nil {
			group = *m.GroupName
		}

		members = append(members, m.FirstName+":"+group)
	}

	if want := []string{"C:G", "A:G", "Loose:none"}; !reflect.DeepEqual(members, want) {
		t.Errorf("members = %v, want %v (in the order added, deleted Gone left out)", members, want)
	}

	if len(got[other]) != 1 || got[other][0].ID != b {
		t.Errorf("other buddy group = %v, want just B", got[other])
	}
}

func TestBuddyGroups(t *testing.T) {
	e := newTestEnv(t)
	g := e.group("G")
	a, b, c := e.student("Ann", g), e.student("Bob", g), e.student("Cy", g)

	e.admin(http.MethodPost, "/api/buddy-groups/quick-create", map[string]any{"student_ids": []any{a}}).
		wantError(http.StatusBadRequest, "At least 2 students are required")
	id := toInt64(e.admin(http.MethodPost, "/api/buddy-groups/quick-create", map[string]any{"student_ids": []any{a, b}}).
		status(http.StatusCreated).object()["id"])
	e.admin(http.MethodPost, "/api/buddy-groups/quick-create", map[string]any{"student_ids": []any{c, b}}).
		wantError(http.StatusBadRequest, "Bob Test is already in a buddy group")

	// Removing members; the group goes away with its last member.
	e.admin(http.MethodDelete, fmt.Sprintf("/api/buddy-groups/%d/members/%d", id, a), nil).status(http.StatusOK)
	if e.row("SELECT 1 FROM buddy_groups WHERE id = ?", id) == nil {
		t.Fatal("group with a member left was deleted")
	}

	e.admin(http.MethodDelete, fmt.Sprintf("/api/buddy-groups/%d/members/%d", id, b), nil).status(http.StatusOK)
	if e.row("SELECT 1 FROM buddy_groups WHERE id = ?", id) != nil {
		t.Fatal("empty buddy group not deleted")
	}

	e.admin(http.MethodDelete, fmt.Sprintf("/api/buddy-groups/%d/members/%d", id, b), nil).wantError(http.StatusNotFound, "Buddy group not found")

	id = toInt64(e.admin(http.MethodPost, "/api/buddy-groups/quick-create", map[string]any{"student_ids": []any{a, c}}).
		status(http.StatusCreated).object()["id"])
	e.admin(http.MethodDelete, fmt.Sprintf("/api/buddy-groups/%d", id), nil).status(http.StatusOK)
	if n := len(e.rows("SELECT 1 FROM buddy_group_members")); n != 0 {
		t.Fatalf("%d members left", n)
	}

	e.admin(http.MethodDelete, fmt.Sprintf("/api/buddy-groups/%d", id), nil).wantError(http.StatusNotFound, "Buddy group not found")
}

func TestBuddyGroupCreateIsAtomic(t *testing.T) {
	e := newTestEnv(t)
	a := e.student("Ann", e.group("G"))
	e.admin(http.MethodPost, "/api/buddy-groups/quick-create", map[string]any{"student_ids": []any{a, 999}}).
		status(http.StatusInternalServerError)
	if n := len(e.rows("SELECT 1 FROM buddy_groups")); n != 0 {
		t.Fatal("a failed create left a buddy group behind")
	}
}

func TestBuddyGroupRoutesRejectBadInput(t *testing.T) {
	e := newTestEnv(t)
	g := e.group("Group")
	st := e.student("Student", g)
	bg := e.buddies(st, e.student("Buddy", g))
	p := fmt.Sprintf
	e.wantRejected(
		notFound("DELETE", "/api/buddy-groups/x", nil, "Buddy group not found"),
		notFound("DELETE", p("/api/buddy-groups/x/members/%d", st), nil, "Buddy group not found"),
		notFound("DELETE", p("/api/buddy-groups/%d/members/x", bg), nil, "Student not found"),
		badJSON("POST", "/api/buddy-groups/quick-create"),
	)
}
