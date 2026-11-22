package server

import (
	"fmt"
	"strings"
	"testing"
)

type commentsRes struct {
	Comments []taskComment `json:"comments"`
	Members  []boardMember `json:"members"`
}

func TestTaskComments(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"bob", "carol"} {
		if _, err := e.s.CreateUser(u, u+"pw", strings.ToUpper(u[:1])+u[1:], ""); err != nil {
			t.Fatal(err)
		}
	}
	alice := newTaskAPI(t, e, "alice", "secret")
	var b taskBoard
	alice.call("POST", "boards", `{"name":"Jobs"}`, 201, &b)
	alice.ops(b.ID, map[string]any{"id": "1", "type": "create", "uri": "card.ics", "uid": "card-1", "kind": "card", "fields": map[string]any{"title": "Fix roof"}})

	// Shared read-only with Bob: he may still comment.
	owner, _ := e.s.UserByName("alice")
	col, _ := e.s.getCollection(owner, kindCal, b.ID)
	if _, err := e.s.shareCollection(owner, col, "bob", false); err != nil {
		t.Fatal(err)
	}
	bob := newTaskAPI(t, e, "bob", "bobpw")
	bobBoard := b.ID + "_shared_by_alice"

	var c1, c2, c3 taskComment
	alice.call("POST", "boards/"+b.ID+"/comments", `{"card":"card-1","body":"First **look**: tiles are loose"}`, 201, &c1)
	if c1.Author != "alice" || c1.Body != "First **look**: tiles are loose" || !c1.Mine || !c1.CanDelete || c1.Created == 0 {
		t.Fatalf("created: %+v", c1)
	}
	bob.call("POST", "boards/"+bobBoard+"/comments", `{"card":"card-1","body":"I can help on Saturday, @alice"}`, 201, &c2)
	alice.call("POST", "boards/"+b.ID+"/comments", `{"card":"card-1","body":"Great @bob, @carol too?"}`, 201, &c3)

	// Newest first, with the members for mentions.
	var list commentsRes
	list = commentsRes{}
	alice.call("GET", "boards/"+b.ID+"/comments?card=card-1", "", 200, &list)
	if len(list.Comments) != 3 || list.Comments[0].ID != c3.ID || list.Comments[2].ID != c1.ID {
		t.Fatalf("order: %+v", list.Comments)
	}
	if len(list.Members) != 2 || list.Members[0].User != "alice" || list.Members[1].User != "bob" || list.Members[1].Name != "Bob" {
		t.Fatalf("members: %+v", list.Members)
	}
	// Bob sees Alice's comments as not his own.
	list = commentsRes{}
	bob.call("GET", "boards/"+bobBoard+"/comments?card=card-1", "", 200, &list)
	if list.Comments[0].Mine || list.Comments[0].CanDelete || !list.Comments[1].Mine || !list.Comments[1].CanDelete {
		t.Fatalf("bob's view: %+v", list.Comments)
	}

	// Only the author edits; the board owner may delete anyone's.
	bob.call("PATCH", fmt.Sprintf("boards/%s/comments/%d", bobBoard, c1.ID), `{"body":"hacked"}`, 403, nil)
	bob.call("DELETE", fmt.Sprintf("boards/%s/comments/%d", bobBoard, c1.ID), "", 403, nil)
	alice.call("PATCH", fmt.Sprintf("boards/%s/comments/%d", b.ID, c2.ID), `{"body":"hacked"}`, 403, nil)
	var edited taskComment
	bob.call("PATCH", fmt.Sprintf("boards/%s/comments/%d", bobBoard, c2.ID), `{"body":"I can help on Sunday, @alice"}`, 200, &edited)
	if edited.Body != "I can help on Sunday, @alice" || edited.Edited == 0 || edited.Created != c2.Created {
		t.Fatalf("edited: %+v", edited)
	}
	bob.call("PATCH", fmt.Sprintf("boards/%s/comments/%d", bobBoard, c2.ID), `{"body":"  "}`, 400, nil)
	alice.call("POST", "boards/"+b.ID+"/comments", `{"card":"card-1","body":""}`, 400, nil)
	alice.call("POST", "boards/"+b.ID+"/comments", `{"card":"nope","body":"x"}`, 404, nil)
	alice.call("GET", "boards/"+b.ID+"/comments?card=nope", "", 404, nil)

	// Others can't reach the board at all.
	carol := newTaskAPI(t, e, "carol", "carolpw")
	carol.call("GET", "boards/"+b.ID+"/comments?card=card-1", "", 404, nil)

	// Mentions notify board members (not the author, not outsiders), once:
	// the edit still mentions Alice, which is no new mention.
	if e.s.notifyOn {
		count := func(user string) int {
			u, _ := e.s.UserByName(user)
			ns, _ := e.s.listNotifications(u.ID, 0)
			n := 0
			for _, x := range ns {
				if x.App == "tasks" {
					n++
					if !strings.Contains(x.Subject, "mentioned you on “Fix roof”") || !strings.Contains(x.Link, "card=card-1") {
						t.Errorf("notification: %+v", x)
					}
				}
			}
			return n
		}
		if count("alice") != 1 || count("bob") != 1 || count("carol") != 0 {
			t.Fatalf("notifications: alice %d bob %d carol %d", count("alice"), count("bob"), count("carol"))
		}
	} else {
		t.Log("notifications off in the test server")
	}

	// Comment counts come with the board list.
	var boards struct{ Boards []taskBoard }
	alice.call("GET", "boards", "", 200, &boards)
	found := false
	for _, x := range boards.Boards {
		if x.ID == b.ID {
			found = true
			if x.Comments["card-1"] != 3 {
				t.Fatalf("counts: %+v", x.Comments)
			}
		}
	}
	if !found {
		t.Fatal("board not listed")
	}
	alice.call("DELETE", fmt.Sprintf("boards/%s/comments/%d", b.ID, c2.ID), "", 204, nil)
	list = commentsRes{}
	alice.call("GET", "boards/"+b.ID+"/comments?card=card-1", "", 200, &list)
	if len(list.Comments) != 2 {
		t.Fatalf("after delete: %+v", list.Comments)
	}

	// Deleting the card deletes its comments.
	alice.ops(b.ID, map[string]any{"id": "2", "type": "delete", "uri": "card.ics"})
	var n int
	e.s.db.QueryRow(`SELECT COUNT(*) FROM task_comments`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d comments left", n)
	}
}
