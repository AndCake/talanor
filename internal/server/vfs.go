package server

import (
	"database/sql"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// A view is the file tree as seen by one viewer: either a user (their own
// files plus the shares they received, mounted at the share's target path),
// or a visitor of a public link (the shared item is the root).
//
// Paths in a view ("vpaths") are translated to (owner, path in the owner's
// storage) before touching the disk or the file cache.

const (
	permRead   = 1
	permUpdate = 2
	permCreate = 4
	permDelete = 8
	permShare  = 16
	permAll    = 31
)

type mount struct {
	share  *share
	owner  *User
	src    string // path in the owner's storage
	target string // path in the viewer's namespace
}

type view struct {
	s        *Server
	user     *User // viewer; nil for public link visitors
	pub      *share
	pubOwner *User
	pubSrc   string

	hrefBase  string   // URL path of the view's root, without trailing slash
	destBases []string // URL paths accepted as Destination roots

	mounts       []*mount
	mountsLoaded bool
	outgoing     map[int64][]*share // shares created by the viewer, by file id
}

func (s *Server) userView(u *User) *view {
	return &view{
		s:        s,
		user:     u,
		hrefBase: s.davRoot() + "/files/" + u.Username,
		destBases: []string{
			s.prefix + "/remote.php/dav/files/" + u.Username,
			s.prefix + "/remote.php/webdav",
		},
	}
}

// publicView returns the view of a public link share, or nil when the
// shared item no longer exists.
func (s *Server) publicView(sh *share, hrefBase string, destBases ...string) (*view, error) {
	owner, err := s.userByID(sh.OwnerID)
	if err != nil {
		return nil, err
	}
	fi, err := s.dbGetFileByID(owner.ID, sh.FileID)
	if err != nil || fi == nil {
		return nil, err
	}
	if fi, err = s.statSync(owner, fi.Path); err != nil || fi == nil {
		return nil, err
	}
	return &view{s: s, pub: sh, pubOwner: owner, pubSrc: fi.Path, hrefBase: hrefBase, destBases: destBases}, nil
}

func (v *view) viewerID() int64 {
	if v.user == nil {
		return 0
	}
	return v.user.ID
}

// getMounts loads the user shares received by the viewer.
func (v *view) getMounts() []*mount {
	if v.mountsLoaded || v.user == nil {
		return v.mounts
	}
	v.mountsLoaded = true
	shares, err := v.s.loadShares(`share_type=0 AND share_with=? AND (expiration=0 OR expiration>?)`,
		v.user.ID, time.Now().Unix()-86400)
	if err != nil {
		v.s.log.Printf("loading shares: %v", err)
		return nil
	}
	for _, sh := range shares {
		owner, err := v.s.userByID(sh.OwnerID)
		if err != nil {
			continue
		}
		fi, err := v.s.dbGetFileByID(owner.ID, sh.FileID)
		if err != nil || fi == nil {
			continue
		}
		// A mount whose parent folder disappeared is moved to the root.
		if p := parentOf(sh.Target); p != "" {
			if st, err := os.Stat(v.s.absPath(v.user, p)); err != nil || !st.IsDir() {
				sh.Target = v.uniqueTarget(baseName(sh.Target), sh.ID)
				v.s.db.Exec(`UPDATE shares SET file_target=? WHERE id=?`, sh.Target, sh.ID)
			}
		}
		v.mounts = append(v.mounts, &mount{share: sh, owner: owner, src: fi.Path, target: sh.Target})
	}
	// Longest target first, so nested lookups pick the most specific mount.
	sort.Slice(v.mounts, func(i, j int) bool { return len(v.mounts[i].target) > len(v.mounts[j].target) })
	return v.mounts
}

// uniqueTarget picks a free name at the root of the viewer's namespace.
func (v *view) uniqueTarget(name string, ignoreShare int64) string {
	ext := ""
	base := name
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		base, ext = name[:i], name[i:]
	}
	for i := 1; ; i++ {
		cand := name
		if i > 1 {
			cand = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
		if _, err := os.Lstat(v.s.absPath(v.user, cand)); err == nil {
			continue
		}
		var n int
		v.s.db.QueryRow(`SELECT COUNT(*) FROM shares WHERE share_type=0 AND share_with=? AND file_target=? AND id!=?`,
			v.user.ID, cand, ignoreShare).Scan(&n)
		if n == 0 {
			return cand
		}
	}
}

// target is a resolved location: where vpath lives in storage.
type target struct {
	owner     *User
	rel       string
	perms     int
	mount     *mount // set when inside a received share
	mountRoot bool
}

func (v *view) resolve(vpath string) target {
	if v.pub != nil {
		return target{owner: v.pubOwner, rel: joinRel(v.pubSrc, vpath), perms: v.pub.Perms}
	}
	for _, m := range v.getMounts() {
		if vpath == m.target || strings.HasPrefix(vpath, m.target+"/") {
			rest := strings.TrimPrefix(strings.TrimPrefix(vpath, m.target), "/")
			return target{owner: m.owner, rel: joinRel(m.src, rest), perms: m.share.Perms, mount: m, mountRoot: rest == ""}
		}
	}
	return target{owner: v.user, rel: vpath, perms: permAll}
}

// vpathFor maps a path in some owner's storage back into the view.
func (v *view) vpathFor(ownerID int64, rel string) (string, bool) {
	under := func(src string) (string, bool) {
		if rel == src {
			return "", true
		}
		if isAncestor(src, rel) {
			return strings.TrimPrefix(strings.TrimPrefix(rel, src), "/"), true
		}
		return "", false
	}
	if v.pub != nil {
		if ownerID != v.pubOwner.ID {
			return "", false
		}
		return under(v.pubSrc)
	}
	if ownerID == v.user.ID {
		return rel, true
	}
	for _, m := range v.getMounts() {
		if m.owner.ID == ownerID {
			if rest, ok := under(m.src); ok {
				return joinRel(m.target, rest), true
			}
		}
	}
	return "", false
}

// node is a file or folder as seen in a view.
type node struct {
	fi    *fileInfo // metadata in the owner's storage (fi.Path is the owner's path)
	vpath string
	target
}

func (n *node) name() string {
	if n.vpath == "" {
		return n.fi.Name
	}
	return baseName(n.vpath)
}

func (v *view) stat(vpath string) (*node, error) {
	t := v.resolve(vpath)
	fi, err := v.s.statSync(t.owner, t.rel)
	if err != nil || fi == nil {
		return nil, err
	}
	n := &node{fi: fi, vpath: vpath, target: t}
	v.decorate([]*node{n})
	return n, nil
}

func (v *view) nodeFor(fi *fileInfo, vpath string) *node {
	return &node{fi: fi, vpath: vpath, target: v.resolve(vpath)}
}

// list returns the children of a folder, including mounted shares.
func (v *view) list(n *node) ([]*node, error) {
	children, err := v.s.syncDir(n.owner, n.fi.Path)
	if err != nil {
		return nil, err
	}
	mountAt := map[string]*mount{}
	if n.mount == nil && v.pub == nil {
		for _, m := range v.getMounts() {
			if parentOf(m.target) == n.vpath {
				mountAt[m.target] = m
			}
		}
	}
	out := make([]*node, 0, len(children)+len(mountAt))
	for _, c := range children {
		vp := joinRel(n.vpath, c.Name)
		if mountAt[vp] != nil {
			continue // shadowed by a mounted share
		}
		out = append(out, v.nodeFor(c, vp))
	}
	for _, m := range mountAt {
		if mn, err := v.stat(m.target); err == nil && mn != nil {
			out = append(out, mn)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].vpath < out[j].vpath })
	v.decorate(out)
	return out, nil
}

// walk returns everything below n from the file cache (no disk scan),
// including the content of mounted shares.
func (v *view) walk(n *node) ([]*node, error) {
	var out []*node
	add := func(owner *User, rel string, mapTo func(string) (string, bool)) error {
		cond, args := descendantsWhere(rel)
		files, err := collectFiles(v.s.db.Query(`SELECT `+fileCols+` FROM files WHERE user_id=? AND `+cond+` ORDER BY path`,
			append([]any{owner.ID}, args...)...))
		if err != nil {
			return err
		}
		for _, f := range files {
			if vp, ok := mapTo(f.Path); ok {
				out = append(out, v.nodeFor(f, vp))
			}
		}
		return nil
	}
	if n.mount != nil || v.pub != nil {
		ownerID := n.owner.ID
		if err := add(n.owner, n.fi.Path, func(p string) (string, bool) { return v.vpathFor(ownerID, p) }); err != nil {
			return nil, err
		}
	} else {
		mounts := v.getMounts()
		shadowed := func(vp string) bool {
			for _, m := range mounts {
				if vp == m.target || strings.HasPrefix(vp, m.target+"/") {
					return true
				}
			}
			return false
		}
		if err := add(v.user, n.fi.Path, func(p string) (string, bool) { return p, !shadowed(p) }); err != nil {
			return nil, err
		}
		for _, m := range mounts {
			if !isAncestor(n.vpath, m.target) {
				continue
			}
			mn, err := v.stat(m.target)
			if err != nil || mn == nil {
				continue
			}
			out = append(out, mn)
			mm := m
			if err := add(m.owner, m.src, func(p string) (string, bool) {
				rest := strings.TrimPrefix(strings.TrimPrefix(p, mm.src), "/")
				return joinRel(mm.target, rest), true
			}); err != nil {
				return nil, err
			}
		}
	}
	v.decorate(out)
	return out, nil
}

// nodeByID finds a file by id if it is visible in the view.
func (v *view) nodeByID(id int64) (*node, error) {
	fi, err := v.s.dbGetFileAnyOwner(id)
	if err != nil || fi == nil {
		return nil, err
	}
	vp, ok := v.vpathFor(fi.OwnerID, fi.Path)
	if !ok {
		return nil, nil
	}
	return v.stat(vp)
}

func (v *view) decorate(nodes []*node) {
	files := make([]*fileInfo, len(nodes))
	for i, n := range nodes {
		files[i] = n.fi
	}
	v.s.applyFavorites(v.viewerID(), files)
}

// outgoingShares returns the shares the viewer created for a file.
func (v *view) outgoingShares(fileID int64) []*share {
	if v.user == nil {
		return nil
	}
	if v.outgoing == nil {
		v.outgoing = map[int64][]*share{}
		shares, _ := v.s.loadShares(`owner_id=?`, v.user.ID)
		for _, sh := range shares {
			v.outgoing[sh.FileID] = append(v.outgoing[sh.FileID], sh)
		}
	}
	return v.outgoing[fileID]
}

// permString returns the Nextcloud WebDAV permission letters for a node.
func (v *view) permString(n *node) string {
	shared := n.mount != nil
	p := ""
	if shared {
		p += "S"
	}
	if !shared && v.pub == nil {
		p += "R" // the owner can share it
	}
	if n.mountRoot {
		p += "M"
	}
	if n.perms&permRead != 0 {
		p += "G"
	}
	if n.perms&permDelete != 0 || n.mountRoot {
		p += "D"
	}
	if n.perms&permUpdate != 0 || n.mountRoot {
		p += "NV"
	}
	if n.fi.IsDir {
		if n.perms&permCreate != 0 {
			p += "CK"
		}
	} else if n.perms&permUpdate != 0 {
		p += "W"
	}
	return p
}

// sharePermissions are the permissions the viewer may grant on the node.
func (v *view) sharePermissions(n *node) int {
	if n.mount != nil || v.pub != nil {
		return 0
	}
	if n.fi.IsDir {
		return permAll
	}
	return permRead | permUpdate | permShare
}

// parseDestination maps a Destination header to a vpath of this view.
func (v *view) parseDestination(d string) (string, error) {
	du, err := parseURLPath(d)
	if err != nil {
		return "", err
	}
	p := strings.Replace(du, "/index.php/", "/", 1)
	for _, base := range v.destBases {
		if len(p) >= len(base) && strings.EqualFold(p[:len(base)], base) && (len(p) == len(base) || p[len(base)] == '/') {
			rel, ok := cleanRel(p[len(base):])
			if !ok {
				break
			}
			return rel, nil
		}
	}
	return "", fmt.Errorf("destination %q is not inside this file tree", d)
}

// moveMountTargets keeps mounted shares inside a folder that the viewer
// renamed or moved.
func (s *Server) moveMountTargets(uid int64, from, to string) {
	cut := len([]rune(from)) + 1
	s.db.Exec(`UPDATE shares SET file_target = ? || substr(file_target, ?)
		WHERE share_type=0 AND share_with=? AND file_target > ? AND file_target < ?`,
		to, cut, uid, from+"/", from+"0")
}

// --- shares storage ---

type share struct {
	ID           int64
	Type         int
	OwnerID      int64
	FileID       int64
	ShareWith    int64
	Target       string
	Perms        int
	Token        string
	PasswordHash string
	Expiration   int64
	Note         string
	Label        string
	HideDownload bool
	Attributes   string
	STime        int64
}

const (
	shareTypeUser = 0
	shareTypeLink = 3
)

const shareCols = `id, share_type, owner_id, file_id, COALESCE(share_with,0), file_target, permissions,
	COALESCE(token,''), password_hash, expiration, note, label, hide_download, attributes, stime`

func scanShare(row interface{ Scan(...any) error }) (*share, error) {
	sh := &share{}
	err := row.Scan(&sh.ID, &sh.Type, &sh.OwnerID, &sh.FileID, &sh.ShareWith, &sh.Target, &sh.Perms,
		&sh.Token, &sh.PasswordHash, &sh.Expiration, &sh.Note, &sh.Label, &sh.HideDownload, &sh.Attributes, &sh.STime)
	return sh, err
}

func (s *Server) loadShares(where string, args ...any) ([]*share, error) {
	rows, err := s.db.Query(`SELECT `+shareCols+` FROM shares WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*share
	for rows.Next() {
		sh, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

func (s *Server) shareByID(id int64) (*share, error) {
	sh, err := scanShare(s.db.QueryRow(`SELECT `+shareCols+` FROM shares WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return sh, err
}

// expired reports whether the share is past its expiration date. The
// expiration date itself is still valid (until the end of that day, UTC).
func (sh *share) expired() bool {
	return sh.Expiration > 0 && time.Now().Unix() >= sh.Expiration+86400
}
