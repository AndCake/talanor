package server

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Calendar sharing between users, like Nextcloud: a shared calendar shows up
// in the recipient's calendar home as "<calendar>_shared_by_<owner>", read
// only or writable. Both see the same events and the same sync state.
// Recipients can give it their own name, color and order, and remove it from
// their home (which ends the share). Resharing is not supported.

const (
	shareRead      = 1
	shareReadWrite = 2
)

// sharedCollections returns the collections shared with u (only the one
// named uri when uri is set).
func (s *Server) sharedCollections(u *User, kind pimKind, uri string) ([]*collection, error) {
	q := `SELECT c.id, c.kind, sh.uri, c.displayname, c.description, c.color, c.components, sh.sort_order, c.timezone, c.synctoken,
		sh.id, sh.access, sh.displayname, sh.color, c.uri, o.username, o.display_name
		FROM collection_shares sh JOIN collections c ON c.id = sh.collection_id JOIN users o ON o.id = c.user_id
		WHERE sh.sharee_id=? AND c.kind=?`
	args := []any{u.ID, kind}
	if uri != "" {
		q += ` AND sh.uri=?`
		args = append(args, uri)
	}
	rows, err := s.db.Query(q+` ORDER BY sh.sort_order, sh.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*collection
	for rows.Next() {
		c := &collection{}
		var access int
		var name, color string
		if err := rows.Scan(&c.ID, &c.Kind, &c.URI, &c.DisplayName, &c.Description, &c.Color, &c.Components, &c.Order, &c.Timezone, &c.SyncToken,
			&c.ShareID, &access, &name, &color, &c.OwnerURI, &c.Owner, &c.OwnerName); err != nil {
			return nil, err
		}
		c.ReadOnly = access != shareReadWrite
		if c.DisplayName == "" {
			c.DisplayName = c.OwnerURI
		}
		c.DisplayName += " (" + c.OwnerName + ")"
		c.defaultName, c.defaultColor = c.DisplayName, c.Color
		if name != "" {
			c.DisplayName = name
		}
		if color != "" {
			c.Color = color
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// saveShareSettings stores the recipient's name, color and order.
// Values equal to the owner's are not stored, so later changes by the owner
// show through.
func (s *Server) saveShareSettings(c *collection) error {
	name, color := c.DisplayName, c.Color
	if name == c.defaultName {
		name = ""
	}
	if strings.EqualFold(color, c.defaultColor) {
		color = ""
	}
	_, err := s.db.Exec(`UPDATE collection_shares SET displayname=?, color=?, sort_order=? WHERE id=?`,
		name, color, c.Order, c.ShareID)
	return err
}

// deleteCollection deletes a collection, or for a shared one ends the share.
func (s *Server) deleteCollection(c *collection) error {
	if c.shared() {
		_, err := s.db.Exec(`DELETE FROM collection_shares WHERE id=?`, c.ShareID)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM collections WHERE id=?`, c.ID)
	return err
}

type calShare struct {
	ID             int64
	User, UserName string
	ReadWrite      bool
}

// collectionShares lists who a collection is shared with.
func (s *Server) collectionShares(c *collection) ([]calShare, error) {
	rows, err := s.db.Query(`SELECT sh.id, u.username, u.display_name, sh.access FROM collection_shares sh
		JOIN users u ON u.id = sh.sharee_id WHERE sh.collection_id=? ORDER BY u.username`, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []calShare
	for rows.Next() {
		var sh calShare
		var access int
		if err := rows.Scan(&sh.ID, &sh.User, &sh.UserName, &access); err != nil {
			return nil, err
		}
		sh.ReadWrite = access == shareReadWrite
		out = append(out, sh)
	}
	return out, rows.Err()
}

// freeCollectionURI returns base or base-2, base-3, … not yet used in the
// user's home (own or shared collections).
func (s *Server) freeCollectionURI(u *User, kind pimKind, base string) string {
	uri := base
	for i := 2; ; i++ {
		if c, _ := s.getCollection(u, kind, uri); c == nil {
			return uri
		}
		uri = fmt.Sprintf("%s-%d", base, i)
	}
}

// shareCollection shares the owner's collection c with the user named to.
func (s *Server) shareCollection(owner *User, c *collection, to string, readWrite bool) (*User, error) {
	if c.shared() {
		return nil, errors.New("calendars shared with you can't be shared further")
	}
	sharee, err := s.UserByName(strings.TrimSpace(to))
	if err != nil {
		return nil, errors.New("please enter a valid user name")
	}
	if sharee.ID == owner.ID {
		return nil, errors.New("you can't share a calendar with yourself")
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM collection_shares WHERE collection_id=? AND sharee_id=?`, c.ID, sharee.ID).Scan(&n)
	if n > 0 {
		return nil, fmt.Errorf("already shared with %s", sharee.Username)
	}
	access := shareRead
	if readWrite {
		access = shareReadWrite
	}
	uri := s.freeCollectionURI(sharee, c.Kind, c.URI+"_shared_by_"+owner.Username)
	_, err = s.db.Exec(`INSERT INTO collection_shares(collection_id, sharee_id, uri, access, created) VALUES(?,?,?,?,?)`,
		c.ID, sharee.ID, uri, access, time.Now().Unix())
	if err == nil {
		name := c.DisplayName
		if name == "" {
			name = c.URI
		}
		if c.Kind == kindCal {
			s.notifyShared(owner, sharee, "calendar", "the calendar", name, "/apps/calendar/", "calshare", strconv.FormatInt(c.ID, 10))
		} else {
			s.notifyShared(owner, sharee, "contacts", "the address book", name, "/apps/contacts/", "abshare", strconv.FormatInt(c.ID, 10))
		}
	}
	return sharee, err
}

// updateCalShare changes the access of one of c's shares; readWrite nil removes it.
func (s *Server) updateCalShare(c *collection, shareID int64, readWrite *bool) error {
	var res interface{ RowsAffected() (int64, error) }
	var err error
	if readWrite == nil {
		res, err = s.db.Exec(`DELETE FROM collection_shares WHERE id=? AND collection_id=?`, shareID, c.ID)
	} else {
		access := shareRead
		if *readWrite {
			access = shareReadWrite
		}
		res, err = s.db.Exec(`UPDATE collection_shares SET access=? WHERE id=? AND collection_id=?`, access, shareID, c.ID)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("share not found")
	}
	return nil
}

// privileges returns the DAV privilege set of the requesting user.
func (c *collection) privileges() string {
	if c.ReadOnly {
		return readOnlyPrivilegeSet
	}
	return privilegeSet
}

// The recipient of a read-only share can still set their own name and color.
const readOnlyPrivilegeSet = `<d:privilege><d:read/></d:privilege>` +
	`<d:privilege><d:read-acl/></d:privilege>` +
	`<d:privilege><d:read-current-user-privilege-set/></d:privilege>` +
	`<d:privilege><d:write-properties/></d:privilege>` +
	`<d:privilege><cal:read-free-busy/></d:privilege>`
