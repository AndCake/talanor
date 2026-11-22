package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Comments on task cards, like Trello or Nextcloud Deck: Markdown text with
// author and time, newest first; authors edit and delete their own, the
// board owner may delete any.
//
// They live in task_comments rather than in the VTODO: CalDAV clients could
// otherwise write comments in someone else's name, and phones have no place
// to show them anyway. A comment belongs to the card's UID, which stays the
// same when the card moves between columns.

const maxCommentLen = 10000

type taskComment struct {
	ID         int64  `json:"id"`
	Card       string `json:"card"`
	Author     string `json:"author"`
	AuthorName string `json:"authorName"`
	Body       string `json:"body"`
	Created    int64  `json:"created"`
	Edited     int64  `json:"edited,omitempty"`
	Mine       bool   `json:"mine,omitempty"`
	CanDelete  bool   `json:"canDelete,omitempty"`
}

type boardMember struct {
	User string `json:"user"`
	Name string `json:"name"`
}

// boardMembers lists the owner and the users the board is shared with.
func (s *Server) boardMembers(c *collection) ([]boardMember, error) {
	rows, err := s.db.Query(`SELECT u.username, u.display_name FROM collections c JOIN users u ON u.id = c.user_id WHERE c.id=?
		UNION SELECT u.username, u.display_name FROM collection_shares sh JOIN users u ON u.id = sh.sharee_id WHERE sh.collection_id=?
		ORDER BY 1`, c.ID, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []boardMember{}
	for rows.Next() {
		var m boardMember
		if err := rows.Scan(&m.User, &m.Name); err != nil {
			return nil, err
		}
		if m.Name == "" {
			m.Name = m.User
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// boardCommentCounts returns the number of comments per card UID.
func (s *Server) boardCommentCounts(c *collection) map[string]int {
	out := map[string]int{}
	rows, err := s.db.Query(`SELECT card_uid, COUNT(*) FROM task_comments WHERE collection_id=? GROUP BY card_uid`, c.ID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var uid string
		var n int
		if rows.Scan(&uid, &n) == nil {
			out[uid] = n
		}
	}
	return out
}

// commentCard returns the card with this UID, or an error.
func (s *Server) commentCard(c *collection, uid string) (*vnode, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, errors.New("missing card")
	}
	var data string
	if err := s.db.QueryRow(`SELECT data FROM objects WHERE collection_id=? AND uid=?`, c.ID, uid).Scan(&data); err != nil {
		return nil, errors.New("the card does not exist (yet)")
	}
	_, t := mainTodo(data)
	if t == nil || isColumn(t) {
		return nil, errors.New("not a card")
	}
	return t, nil
}

func cleanCommentBody(body string) (string, error) {
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if body == "" {
		return "", errors.New("the comment is empty")
	}
	if len([]rune(body)) > maxCommentLen {
		return "", errors.New("the comment is too long")
	}
	return body, nil
}

func (s *Server) scanComment(row interface{ Scan(...any) error }, u *User, c *collection) (*taskComment, error) {
	var cm taskComment
	var uid sql.NullInt64
	if err := row.Scan(&cm.ID, &cm.Card, &uid, &cm.Author, &cm.AuthorName, &cm.Body, &cm.Created, &cm.Edited); err != nil {
		return nil, err
	}
	cm.Mine = uid.Valid && uid.Int64 == u.ID
	cm.CanDelete = cm.Mine || !c.shared()
	return &cm, nil
}

const commentCols = `id, card_uid, user_id, author, author_name, body, created, edited`

func (s *Server) getComment(u *User, c *collection, id int64) (*taskComment, error) {
	return s.scanComment(s.db.QueryRow(`SELECT `+commentCols+` FROM task_comments WHERE id=? AND collection_id=?`, id, c.ID), u, c)
}

// handleTaskComments serves boards/<id>/comments[/<comment id>]:
//
//	GET    ?card=<uid>   the card's comments (newest first) and the board's members
//	POST   {card, body}  add a comment
//	PATCH  /<id> {body}  change your own comment
//	DELETE /<id>         delete your own comment (the board owner: any)
//
// Read-only members of a shared board may comment too: commenting does not
// change the card.
func (s *Server) handleTaskComments(w http.ResponseWriter, r *http.Request, u *User, c *collection, idStr string) {
	if idStr == "" {
		switch r.Method {
		case http.MethodGet:
			card := r.URL.Query().Get("card")
			if _, err := s.commentCard(c, card); err != nil {
				taskError(w, http.StatusNotFound, err.Error())
				return
			}
			rows, err := s.db.Query(`SELECT `+commentCols+` FROM task_comments WHERE collection_id=? AND card_uid=? ORDER BY created DESC, id DESC`,
				c.ID, card)
			if err != nil {
				s.serverError(w, err)
				return
			}
			defer rows.Close()
			list := []*taskComment{}
			for rows.Next() {
				cm, err := s.scanComment(rows, u, c)
				if err != nil {
					s.serverError(w, err)
					return
				}
				list = append(list, cm)
			}
			members, err := s.boardMembers(c)
			if err != nil {
				s.serverError(w, err)
				return
			}
			writeJSON(w, 200, map[string]any{"comments": list, "members": members})
		case http.MethodPost:
			var in struct{ Card, Body string }
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<17)).Decode(&in); err != nil {
				taskError(w, 400, "invalid request")
				return
			}
			t, err := s.commentCard(c, in.Card)
			if err != nil {
				taskError(w, http.StatusNotFound, err.Error())
				return
			}
			body, err := cleanCommentBody(in.Body)
			if err != nil {
				taskError(w, 400, err.Error())
				return
			}
			name := u.DisplayName
			if name == "" {
				name = u.Username
			}
			res, err := s.db.Exec(`INSERT INTO task_comments(collection_id, card_uid, user_id, author, author_name, body, created, edited) VALUES(?,?,?,?,?,?,?,0)`,
				c.ID, strings.TrimSpace(in.Card), u.ID, u.Username, name, body, time.Now().Unix())
			if err != nil {
				s.serverError(w, err)
				return
			}
			id, _ := res.LastInsertId()
			cm, err := s.getComment(u, c, id)
			if err != nil {
				s.serverError(w, err)
				return
			}
			s.notifyMentions(u, c, t, cm, "")
			writeJSON(w, http.StatusCreated, cm)
		default:
			taskError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		taskError(w, 404, "comment not found")
		return
	}
	cm, err := s.getComment(u, c, id)
	if errors.Is(err, sql.ErrNoRows) {
		taskError(w, 404, "comment not found")
		return
	} else if err != nil {
		s.serverError(w, err)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		if !cm.Mine {
			taskError(w, http.StatusForbidden, "you can only change your own comments")
			return
		}
		var in struct{ Body string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<17)).Decode(&in); err != nil {
			taskError(w, 400, "invalid request")
			return
		}
		body, err := cleanCommentBody(in.Body)
		if err != nil {
			taskError(w, 400, err.Error())
			return
		}
		if body != cm.Body {
			old := cm.Body
			if _, err := s.db.Exec(`UPDATE task_comments SET body=?, edited=? WHERE id=?`, body, time.Now().Unix(), id); err != nil {
				s.serverError(w, err)
				return
			}
			if cm, err = s.getComment(u, c, id); err != nil {
				s.serverError(w, err)
				return
			}
			if t, err := s.commentCard(c, cm.Card); err == nil {
				s.notifyMentions(u, c, t, cm, old)
			}
		}
		writeJSON(w, 200, cm)
	case http.MethodDelete:
		if !cm.CanDelete {
			taskError(w, http.StatusForbidden, "you can only delete your own comments")
			return
		}
		if _, err := s.db.Exec(`DELETE FROM task_comments WHERE id=?`, id); err != nil {
			s.serverError(w, err)
			return
		}
		s.db.Exec(`DELETE FROM notifications WHERE app='tasks' AND object_type='comment' AND object_id=?`, idStr)
		w.WriteHeader(http.StatusNoContent)
	default:
		taskError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

var mentionRe = regexp.MustCompile(`(?:^|[^\w@])@([a-zA-Z0-9_.@-]{1,64})`)

// mentionedUsers returns the lower-case user names mentioned in text.
func mentionedUsers(text string) map[string]bool {
	out := map[string]bool{}
	for _, m := range mentionRe.FindAllStringSubmatch(text, -1) {
		out[strings.ToLower(strings.TrimRight(m[1], ".-"))] = true
	}
	return out
}

// notifyMentions notifies the board members mentioned in the comment (on
// an edit only those not mentioned before), never the author.
func (s *Server) notifyMentions(author *User, c *collection, card *vnode, cm *taskComment, oldBody string) {
	now := mentionedUsers(cm.Body)
	if len(now) == 0 {
		return
	}
	before := mentionedUsers(oldBody)
	members, err := s.boardMembers(c)
	if err != nil {
		return
	}
	title := card.text("SUMMARY")
	excerpt := []rune(cm.Body)
	if len(excerpt) > 200 {
		excerpt = append(excerpt[:200], '…')
	}
	for _, m := range members {
		name := strings.ToLower(m.User)
		if !now[name] || before[name] || strings.EqualFold(m.User, author.Username) {
			continue
		}
		to, err := s.UserByName(m.User)
		if err != nil || to == nil {
			continue
		}
		s.notify(to, Notification{App: "tasks", Subject: cm.AuthorName + " mentioned you on “" + title + "”",
			Message: string(excerpt), Link: "/apps/tasks/?card=" + url.QueryEscape(cm.Card),
			ObjectType: "comment", ObjectID: strconv.FormatInt(cm.ID, 10)})
	}
}
