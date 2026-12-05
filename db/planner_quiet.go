package db

import (
	"fmt"
	"strings"
	"time"
)

// PlanningFingerprint summarizes the planner-relevant part of the graph: per
// kind and state, the node count and max id, over goals, intents, findings and
// hints. Facts and digests are left out (a running intent's facts are consumed
// when it finishes, and its state change is counted here), and updated_at is
// not used because claim renewal bumps it every few seconds. The planner's
// heartbeat skip (docs/planner-heartbeat-quiet.md) compares it across rounds.
func (s *ExplorationStore) PlanningFingerprint() (string, error) {
	rows, err := s.db.Query(`SELECT kind, state, count(*), max(id) FROM exploration_nodes
WHERE exploration_id=$1 AND kind IN ('goal','intent','finding','hint')
GROUP BY kind, state ORDER BY kind, state`, s.expID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var kind, state string
		var n, maxID int64
		if err := rows.Scan(&kind, &state, &n, &maxID); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%s/%s=%d@%d;", kind, state, n, maxID)
	}
	return b.String(), rows.Err()
}

// CountQuietRunningIntents counts running intents with no activity row in the
// last quiet window. The claim time is not stored, so an intent with no
// activity yet is measured from its creation: one that waited in the frontier
// longer than the window and was just claimed counts as quiet until its first
// activity, which errs toward planning.
func (s *ExplorationStore) CountQuietRunningIntents(quiet time.Duration) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='running'
AND COALESCE((SELECT max(a.created_at) FROM activity a
              WHERE a.exploration_id=$1 AND a.node_id=n.id), n.created_at)
    < now() - $2 * INTERVAL '1 second'`, s.expID, quiet.Seconds()).Scan(&n)
	return n, err
}
