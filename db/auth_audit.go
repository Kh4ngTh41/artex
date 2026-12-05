// Ported from AntiFox (AGPL-3.0), db/audit.go
//
// Login and account-management audit (auth_audit, 0034_rbac.sql).

package db

import (
	"strconv"
	"strings"
	"time"
)

// AuthAudit is one auth_audit row. UserID is nil for an unknown username or
// a deleted user.
type AuthAudit struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UserID    *int64    `json:"user_id,omitempty"`
	Username  string    `json:"username"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Result    string    `json:"result"`
	ClientIP  string    `json:"client_ip"`
	Message   string    `json:"message"`
}

// Audit results.
const (
	AuditSuccess = "success"
	AuditFailure = "failure"
)

// RecordAuthAudit writes one audit row. Text fields are cut to the column
// limits so a long typed username cannot make the insert fail.
func (d *DB) RecordAuthAudit(e AuthAudit) error {
	if e.Result != AuditFailure {
		e.Result = AuditSuccess
	}
	_, err := d.Exec(`INSERT INTO auth_audit (user_id, username, actor, action, result, client_ip, message)
VALUES ($1, $2, $3, $4, $5, $6, $7)`, e.UserID, cutRunes(e.Username, 128), cutRunes(e.Actor, 128), e.Action, e.Result,
		cutUTF8(e.ClientIP, 64), cutUTF8(e.Message, 1024))
	return err
}

func cutRunes(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// AuthAuditFilter narrows ListAuthAudit. Empty fields match everything.
type AuthAuditFilter struct {
	Username string
	Action   string
	Result   string
	Limit    int
	Offset   int
}

// ListAuthAudit returns rows newest first and the total that match.
func (d *DB) ListAuthAudit(f AuthAuditFilter) ([]AuthAudit, int, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	where := "WHERE TRUE"
	var args []any
	add := func(cond, v string) {
		args = append(args, v)
		where += " AND " + strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args)))
	}
	if f.Username != "" {
		add("lower(username)=lower(?)", f.Username)
	}
	if f.Action != "" {
		add("action=?", f.Action)
	}
	if f.Result != "" {
		add("result=?", f.Result)
	}
	var total int
	if err := d.QueryRow(`SELECT count(*) FROM auth_audit `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := d.Query(`SELECT id, created_at, user_id, username, actor, action, result, client_ip, message FROM auth_audit `+where+
		` ORDER BY created_at DESC, id DESC LIMIT $`+strconv.Itoa(len(args)-1)+` OFFSET $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []AuthAudit{}
	for rows.Next() {
		var a AuthAudit
		if err := rows.Scan(&a.ID, &a.CreatedAt, &a.UserID, &a.Username, &a.Actor, &a.Action, &a.Result, &a.ClientIP, &a.Message); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}
