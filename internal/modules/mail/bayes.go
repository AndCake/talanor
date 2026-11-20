package mail

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	gomail "github.com/emersion/go-message/mail"
)

// The learned junk filter: a statistical (Bayesian) filter per user in
// the style of SpamBayes (Robinson's token probabilities, Fisher's chi²
// combination). It learns when the user moves mail into Junk (spam) or out
// of it (good mail), from the web client or a mail program. Counts per
// token live in mail_bayes, totals in mail_bayes_users; each message
// remembers how it was learned (mail_messages.learned: 1 spam, -1 good) so
// that moving it back and forth corrects the counts instead of adding up.

const (
	minTrained   = 10   // spam and good messages each before the filter is used
	maxTokens    = 1500 // per message
	bayesClues   = 150  // most telling tokens used for a decision
	bayesS       = 0.45 // strength of the prior for rare tokens
	bayesX       = 0.5  // prior probability of an unknown token
	minClueDelta = 0.1  // tokens closer than this to 0.5 are ignored
)

type bayes struct {
	mu sync.Mutex // one training at a time (read-modify-write of the counts)
}

var (
	reWord = regexp.MustCompile(`[\p{L}\p{N}][\p{L}\p{N}'’$€£%-]*`)
	reURL  = regexp.MustCompile(`(?i)\bhttps?://([a-z0-9.-]+)`)
)

// tokenize turns a message into the set of tokens the filter counts:
// words of the subject and the text, the sender's address and domain,
// the domains of links, and the names and types of attachments.
func tokenize(raw []byte) []string {
	set := map[string]bool{}
	add := func(t string) {
		if len(set) < maxTokens && len(t) <= 60 {
			set[t] = true
		}
	}
	words := func(prefix, text string) {
		for _, w := range reWord.FindAllString(text, -1) {
			w = strings.ToLower(strings.Trim(w, "'’-"))
			n := len([]rune(w))
			if n < 3 || n > 24 {
				continue
			}
			if isNumber(w) && n > 4 {
				w = "#num" // long numbers are noise (order numbers, phone numbers)
			}
			add(prefix + w)
		}
	}
	e, err := readMessage(raw)
	if err != nil {
		return nil
	}
	h := gomail.Header{Header: e.Header}
	subj, _ := h.Subject()
	words("s:", subj)
	if from := addrList(h, "From"); len(from) > 0 {
		a := strings.ToLower(from[0].Email)
		add("from:" + a)
		if d := domainOf(a); d != "" {
			add("fromdom:" + d)
		}
		words("fn:", from[0].Name)
	}
	if rt := addrList(h, "Reply-To"); len(rt) > 0 {
		add("replyto:" + domainOf(strings.ToLower(rt[0].Email)))
	}
	if h.Get("List-Unsubscribe") != "" {
		add("h:list")
	}
	v := viewMessage(raw)
	text := v.Text
	if len(text) > 64<<10 {
		text = text[:64<<10]
	}
	words("", text)
	for _, mm := range reURL.FindAllStringSubmatch(v.Text+" "+v.html, 200) {
		host := strings.ToLower(strings.TrimSuffix(mm[1], "."))
		add("url:" + host)
		if o := orgDomain(host); o != host {
			add("url:" + o)
		}
	}
	if v.HasHTML {
		add("h:html")
		if v.RemoteImgs {
			add("h:remoteimg")
		}
	}
	for _, a := range v.Attachments {
		add("att:" + strings.ToLower(a.Type))
		if i := strings.LastIndexByte(a.Name, '.'); i >= 0 {
			add("attext:" + strings.ToLower(a.Name[i+1:]))
		}
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func isNumber(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

type tokenCount struct{ spam, ham int }

// counts loads the counts of toks for a user.
func (st *store) bayesCounts(uid int64, toks []string) (map[string]tokenCount, error) {
	out := map[string]tokenCount{}
	for len(toks) > 0 {
		n := min(len(toks), 400)
		chunk := toks[:n]
		toks = toks[n:]
		args := []any{uid}
		for _, t := range chunk {
			args = append(args, t)
		}
		rows, err := st.db.Query(`SELECT token, spam, ham FROM mail_bayes WHERE user_id=? AND token IN (?`+
			strings.Repeat(",?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var t string
			var c tokenCount
			rows.Scan(&t, &c.spam, &c.ham)
			out[t] = c
		}
		rows.Close()
	}
	return out, nil
}

// classify returns the spam probability of a message for a user; ok is
// false while the filter has not learned enough.
func (b *bayes) classify(st *store, uid int64, toks []string) (float64, bool) {
	var nspam, nham int
	st.db.QueryRow(`SELECT spam, ham FROM mail_bayes_users WHERE user_id=?`, uid).Scan(&nspam, &nham)
	if nspam < minTrained || nham < minTrained || len(toks) == 0 {
		return 0, false
	}
	counts, err := st.bayesCounts(uid, toks)
	if err != nil {
		return 0, false
	}
	var clues []float64
	for _, c := range counts {
		if c.spam+c.ham == 0 {
			continue
		}
		sr := float64(c.spam) / float64(nspam)
		hr := float64(c.ham) / float64(nham)
		p := sr / (sr + hr)
		n := float64(c.spam + c.ham)
		f := (bayesS*bayesX + n*p) / (bayesS + n)
		if math.Abs(f-0.5) >= minClueDelta {
			clues = append(clues, f)
		}
	}
	return combine(clues), true
}

// combine is Fisher's chi² combination of token probabilities (SpamBayes):
// 0 is surely good, 1 surely spam, 0.5 undecided.
func combine(clues []float64) float64 {
	if len(clues) == 0 {
		return 0.5
	}
	sort.Slice(clues, func(i, j int) bool { return math.Abs(clues[i]-0.5) > math.Abs(clues[j]-0.5) })
	if len(clues) > bayesClues {
		clues = clues[:bayesClues]
	}
	var lnS, lnH float64
	for _, f := range clues {
		f = min(max(f, 0.0001), 0.9999)
		lnS += math.Log(1 - f)
		lnH += math.Log(f)
	}
	n := len(clues)
	s := 1 - chi2Q(-2*lnS, 2*n)
	h := 1 - chi2Q(-2*lnH, 2*n)
	return (s - h + 1) / 2
}

// chi2Q is the probability that chi² with v (even) degrees of freedom is
// at least x2.
func chi2Q(x2 float64, v int) float64 {
	m := x2 / 2
	term := math.Exp(-m)
	sum := term
	for i := 1; i < v/2; i++ {
		term *= m / float64(i)
		sum += term
	}
	return min(sum, 1)
}

// train learns a message as spam or good mail; a message learned the
// other way before is unlearned first, one learned the same way is left.
func (b *bayes) train(st *store, uid, msgID int64, toks []string, spam bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	want := -1
	if spam {
		want = 1
	}
	var was int
	if err := st.db.QueryRow(`SELECT learned FROM mail_messages WHERE id=? AND user_id=?`, msgID, uid).Scan(&was); err != nil {
		return err
	}
	if was == want {
		return nil
	}
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	apply := func(ds, dh int) error {
		stmt, err := tx.Prepare(`INSERT INTO mail_bayes(user_id, token, spam, ham, updated) VALUES(?, ?, ?, ?, ?)
			ON CONFLICT(user_id, token) DO UPDATE SET spam=max(0, spam+excluded.spam), ham=max(0, ham+excluded.ham), updated=excluded.updated`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, t := range toks {
			if _, err := stmt.Exec(uid, t, ds, dh, now); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`INSERT INTO mail_bayes_users(user_id, spam, ham) VALUES(?, max(0, ?), max(0, ?))
			ON CONFLICT(user_id) DO UPDATE SET spam=max(0, spam+?), ham=max(0, ham+?)`, uid, ds, dh, ds, dh)
		return err
	}
	switch was {
	case 1:
		err = apply(-1, 0)
	case -1:
		err = apply(0, -1)
	}
	if err != nil {
		return err
	}
	if spam {
		err = apply(1, 0)
	} else {
		err = apply(0, 1)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE mail_messages SET learned=? WHERE id=?`, want, msgID); err != nil {
		return err
	}
	return tx.Commit()
}

// reset forgets everything the filter learned for a user.
func (b *bayes) reset(st *store, uid int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM mail_bayes WHERE user_id=?`, `DELETE FROM mail_bayes_users WHERE user_id=?`,
		`UPDATE mail_messages SET learned=0 WHERE user_id=? AND learned<>0`} {
		if _, err := tx.Exec(q, uid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// prune drops tokens that were seen once and not again for four months,
// and tokens whose counts went back to zero.
func (b *bayes) prune(st *store) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st.db.Exec(`DELETE FROM mail_bayes WHERE spam+ham=0 OR (spam+ham<=1 AND updated<?)`,
		time.Now().Add(-120*24*time.Hour).Unix())
}
