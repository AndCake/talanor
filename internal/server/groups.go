package server

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Groups of users. The group "admin" makes its members administrators;
// it always exists and keeps at least one member.

const AdminGroup = "admin"

// Group is a group of users.
type Group struct {
	ID          int64
	Name        string
	DisplayName string
	Members     int
}

var errLastAdmin = errors.New("the last administrator cannot be removed; make someone else an administrator first")

// ensureAdminGroup creates the admin group. When it has no members (a
// server from before administrators existed), the oldest full account
// becomes the administrator.
func (s *Server) ensureAdminGroup() error {
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO user_groups(name, display_name, created) VALUES(?, 'Administrators', ?)`,
		AdminGroup, time.Now().Unix()); err != nil {
		return err
	}
	if s.adminCount() > 0 {
		return nil
	}
	u, err := scanUser(s.db.QueryRow(`SELECT ` + userCols + ` FROM users WHERE limited=0 ORDER BY id LIMIT 1`))
	if err != nil {
		return nil // no accounts yet: the setup page creates the first administrator
	}
	if err := s.AddToGroup(AdminGroup, u.Username); err != nil {
		return err
	}
	s.log.Printf("%s is now the administrator (Administration is in the app bar)", u.Username)
	return nil
}

func (s *Server) adminCount() int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM user_group_members m JOIN user_groups g ON g.id=m.group_id WHERE g.name=?`, AdminGroup).Scan(&n)
	return n
}

// IsAdmin tells whether u is an administrator.
func (s *Server) IsAdmin(u *User) bool {
	if u == nil || u.Limited {
		return false
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM user_group_members m JOIN user_groups g ON g.id=m.group_id WHERE g.name=? AND m.user_id=?`,
		AdminGroup, u.ID).Scan(&n)
	return n > 0
}

func validGroupName(name string) error {
	if !validUsername.MatchString(name) {
		return fmt.Errorf("invalid group name %q (allowed: letters, digits, _ . @ -)", name)
	}
	return nil
}

// Groups lists all groups with their member counts.
func (s *Server) Groups() ([]Group, error) {
	rows, err := s.db.Query(`SELECT g.id, g.name, g.display_name, (SELECT COUNT(*) FROM user_group_members m WHERE m.group_id=g.id)
		FROM user_groups g ORDER BY g.name=? DESC, g.name`, AdminGroup)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var g Group
		rows.Scan(&g.ID, &g.Name, &g.DisplayName, &g.Members)
		if g.DisplayName == "" {
			g.DisplayName = g.Name
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// CreateGroup adds a group.
func (s *Server) CreateGroup(name, displayName string) error {
	name = strings.TrimSpace(name)
	if err := validGroupName(name); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO user_groups(name, display_name, created) VALUES(?,?,?)`, name, strings.TrimSpace(displayName), time.Now().Unix())
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return fmt.Errorf("the group %q exists already", name)
	}
	return err
}

// RenameGroup changes a group's display name.
func (s *Server) RenameGroup(name, displayName string) error {
	res, err := s.db.Exec(`UPDATE user_groups SET display_name=? WHERE name=?`, strings.TrimSpace(displayName), name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteGroup removes a group (not the admin group).
func (s *Server) DeleteGroup(name string) error {
	if strings.EqualFold(name, AdminGroup) {
		return errors.New("the admin group cannot be deleted")
	}
	res, err := s.db.Exec(`DELETE FROM user_groups WHERE name=?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AddToGroup makes a user a member of a group.
func (s *Server) AddToGroup(group, username string) error {
	u, err := s.UserByName(username)
	if err != nil {
		return fmt.Errorf("no user %q", username)
	}
	if strings.EqualFold(group, AdminGroup) && u.Limited {
		return errors.New("chat-only members cannot be administrators")
	}
	res, err := s.db.Exec(`INSERT OR IGNORE INTO user_group_members(group_id, user_id) SELECT id, ? FROM user_groups WHERE name=?`, u.ID, group)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var id int64
		if s.db.QueryRow(`SELECT id FROM user_groups WHERE name=?`, group).Scan(&id) != nil {
			return fmt.Errorf("no group %q", group)
		}
	}
	return nil
}

// RemoveFromGroup ends a membership; the last administrator stays.
func (s *Server) RemoveFromGroup(group, username string) error {
	u, err := s.UserByName(username)
	if err != nil {
		return fmt.Errorf("no user %q", username)
	}
	if strings.EqualFold(group, AdminGroup) && s.IsAdmin(u) && s.adminCount() <= 1 {
		return errLastAdmin
	}
	_, err = s.db.Exec(`DELETE FROM user_group_members WHERE user_id=? AND group_id=(SELECT id FROM user_groups WHERE name=?)`, u.ID, group)
	return err
}

// UserGroups lists the names of u's groups.
func (s *Server) UserGroups(u *User) []string {
	rows, err := s.db.Query(`SELECT g.name FROM user_groups g JOIN user_group_members m ON m.group_id=g.id WHERE m.user_id=? ORDER BY g.name`, u.ID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

// GroupMembers lists the members of a group.
func (s *Server) GroupMembers(group string) ([]*User, error) {
	rows, err := s.db.Query(`SELECT `+prefixCols(userCols, "u.")+` FROM users u JOIN user_group_members m ON m.user_id=u.id
		JOIN user_groups g ON g.id=m.group_id WHERE g.name=? ORDER BY u.username`, group)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
